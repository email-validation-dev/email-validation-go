package emailvalidation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// baseURLPattern admits https, or plain http to a loopback host only.
var baseURLPattern = regexp.MustCompile(`\A(?:https://|http://(?:localhost|127\.0\.0\.1|\[::1\])(?::[0-9]+)?(?:/|\z))`)

// namesHost reports whether a base URL names a host: the authority (after "://", up to the first "/",
// "\", "?" or "#") without its user info and port, or the inside of its "[...]", percent-decoded, must hold a byte
// other than '.' and ':', and no space or control character.
func namesHost(raw string) bool {
	rest := raw[strings.Index(raw, "://")+3:]
	if end := strings.IndexAny(rest, "/\\?#"); end >= 0 {
		rest = rest[:end]
	}
	host := rest[strings.LastIndex(rest, "@")+1:]
	if strings.HasPrefix(host, "[") {
		end := strings.Index(host, "]")
		if end < 0 {
			return false
		}
		host = host[1:end]
	} else if colon := strings.Index(host, ":"); colon >= 0 {
		host = host[:colon]
	}
	named := false
	for i := 0; i < len(host); i++ {
		b := host[i]
		if b == '%' {
			if i+2 >= len(host) {
				return false
			}
			n, err := strconv.ParseUint(host[i+1:i+3], 16, 8)
			if err != nil {
				return false
			}
			b, i = byte(n), i+2
		}
		if b <= 0x20 || b == 0x7f {
			return false
		}
		named = named || (b != '.' && b != ':')
	}
	return named
}

// Client calls the email-validation.org REST API. Create it once with New and share it: it is safe for concurrent
// use. Every method that calls the API takes a context.Context first; cancelling it stops the call (and any retry or
// poll wait) at once with a ConnectionError whose Code is CodeAborted (errors.Is(err, context.Canceled) also holds).
type Client struct {
	// Bulk runs bulk jobs.
	Bulk *BulkService

	apiKey       string
	baseURL      string
	timeout      time.Duration
	maxRetries   int
	maxRetryWait time.Duration
	transport    Transport
	ownsHTTP     *HTTPTransport
	userAgent    string
	sleep        func(ctx context.Context, d time.Duration) error
	now          func() time.Time
}

// Option configures a Client.
type Option func(*settings)

type settings struct {
	baseURL      string
	timeout      time.Duration
	maxRetries   int
	maxRetryWait time.Duration
	transport    Transport
	httpClient   *http.Client
	sleep        func(ctx context.Context, d time.Duration) error
	now          func() time.Time
}

// WithBaseURL sets the API base URL (default DefaultBaseURL). It must start with https://, or with http:// only to
// localhost, 127.0.0.1 or [::1] (local testing); trailing slashes are removed.
func WithBaseURL(baseURL string) Option { return func(s *settings) { s.baseURL = baseURL } }

// WithTimeout sets the timeout of each attempt (default 30 s; must be > 0). For JSON calls it bounds the whole
// attempt: connect, send and the full response (Bulk.Create with Emails gets min(size, 4 MiB) ÷ 128 KiB/s more,
// for its list to leave the machine). For transfers (Bulk.Create with a File, Bulk.Results,
// Bulk.ResultsStream and Bulk.Download) it is an idle timeout: the attempt fails only when no byte was sent or
// received for that long, so a slow but progressing 100 MB upload or download is never cut. A check may take up to
// 15 s on our side: keep it a few seconds above the Validate TimeoutSeconds. WithRequestTimeout changes it for one
// call.
func WithTimeout(d time.Duration) Option { return func(s *settings) { s.timeout = d } }

type requestTimeoutKey struct{}

// WithRequestTimeout returns a context that replaces the client's timeout (WithTimeout) for the calls made with it,
// with the same JSON and transfer rules; its expiry is a ConnectionError with code timeout. d must be > 0 (a call
// with another value fails with an error wrapping ErrInvalidArgument before sending). A plain context deadline is
// different: it ends the whole call, retries included, with code aborted.
func WithRequestTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, requestTimeoutKey{}, d)
}

func (c *Client) timeoutFor(ctx context.Context) (time.Duration, error) {
	if d, ok := ctx.Value(requestTimeoutKey{}).(time.Duration); ok {
		if d <= 0 {
			return 0, argError("the request timeout must be positive")
		}
		return d, nil
	}
	return c.timeout, nil
}

// WithMaxRetries sets how many times a call is retried after the first attempt (default 2; negative means 0).
func WithMaxRetries(n int) Option { return func(s *settings) { s.maxRetries = n } }

// WithMaxRetryWait sets the longest single wait the client accepts before a retry (default 10 s; negative
// means 0). A longer Retry-After ends the call with the error instead.
func WithMaxRetryWait(d time.Duration) Option { return func(s *settings) { s.maxRetryWait = d } }

// WithHTTPClient sends requests with your *http.Client (proxies, custom TLS). The client is copied so that
// redirects are never followed; yours is not modified or closed.
func WithHTTPClient(c *http.Client) Option { return func(s *settings) { s.httpClient = c } }

// WithTransport replaces the HTTP stack (see Transport). It takes precedence over WithHTTPClient.
func WithTransport(t Transport) Option { return func(s *settings) { s.transport = t } }

// New creates a client. apiKey is your secret API key (ev_live_…): keep it on the server. It returns an error
// wrapping ErrInvalidArgument for an empty key, a key with anything but visible ASCII characters, a base URL that is
// not http(s) or a timeout that is not positive.
func New(apiKey string, opts ...Option) (*Client, error) {
	s := settings{
		baseURL:      DefaultBaseURL,
		timeout:      DefaultTimeout,
		maxRetries:   DefaultMaxRetries,
		maxRetryWait: DefaultMaxRetryWait,
	}
	for _, o := range opts {
		if o != nil {
			o(&s)
		}
	}
	if !validKey(apiKey) {
		return nil, argError("an API key is required (visible ASCII characters, no whitespace)")
	}
	base := strings.TrimRight(s.baseURL, "/")
	// plain http only to this machine: anywhere else the key would cross the network in clear; and the URL must name
	// a host (https:///v1 would otherwise give every call the host v1)
	if !baseURLPattern.MatchString(base) || !namesHost(s.baseURL) {
		return nil, argError("the base URL must be an https URL (plain http only to localhost)")
	}
	if s.timeout <= 0 {
		return nil, argError("the timeout must be positive")
	}
	c := &Client{
		apiKey:       apiKey,
		baseURL:      base,
		timeout:      s.timeout,
		maxRetries:   max(0, s.maxRetries),
		maxRetryWait: max(0, s.maxRetryWait),
		transport:    s.transport,
		userAgent:    "email-validation-go/" + Version + " (" + runtime.Version() + ")",
		sleep:        s.sleep,
		now:          s.now,
	}
	if c.transport == nil {
		hc := s.httpClient
		if hc == nil {
			// the SDK's own connections: never the process-wide http.DefaultTransport, which other code shares (Close
			// would drop its idle connections) and may have replaced (a retrying wrapper could send a Validate twice)
			hc = &http.Client{Transport: ownRoundTripper()}
		}
		t := NewHTTPTransport(hc)
		c.transport = t
		if s.httpClient == nil {
			c.ownsHTTP = t
		}
	}
	if c.sleep == nil {
		c.sleep = sleepContext
	}
	if c.now == nil {
		c.now = time.Now
	}
	c.Bulk = &BulkService{c: c}
	return c, nil
}

// validKey reports whether k is visible ASCII, as every key is.
func validKey(k string) bool {
	for i := 0; i < len(k); i++ {
		if k[i] < '!' || k[i] > '~' {
			return false
		}
	}
	return k != ""
}

// Close releases idle connections of the HTTP client the SDK created: its own connections, never those of
// http.DefaultTransport. It never closes a client or transport you supplied. The Client must not be used afterwards.
func (c *Client) Close() error {
	if c.ownsHTTP != nil {
		c.ownsHTTP.closeIdleConnections()
	}
	return nil
}

// String shows the base URL only: never the API key.
func (c Client) String() string {
	return fmt.Sprintf("emailvalidation.Client{baseURL: %q, apiKey: [redacted]}", c.baseURL)
}

// GoString is the same as String.
func (c Client) GoString() string { return c.String() }

// Format applies String to every verb, so no format verb prints the API key.
func (c Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// Bool returns a pointer to b, for optional fields such as ValidateOptions.Fresh.
func Bool(b bool) *bool { return &b }

// ValidateOptions are the optional arguments of Validate. The zero value sends none.
type ValidateOptions struct {
	// IPAddress is the IP address the person used when they gave you the address.
	IPAddress string
	// TimeoutSeconds is how long the service may spend on the check: 5–15 seconds (0 = server default, 10).
	// Keep the client timeout (WithTimeout) a few seconds above it.
	TimeoutSeconds int
	// Fresh set to true checks the address again even when it was checked in the last 12 months (by default such
	// a check's definite result may be returned; ProcessedAt is when the answer was produced). nil = server
	// default (false).
	Fresh *bool
}

// Validate checks one address. It costs 1 credit unless the result is unknown or answered locally (free). The
// address is sent as is, in a POST body. Sandbox addresses (SandboxAddress) are free.
//
// A Validate that got no answer is not retried, because the check may already have been charged; 429 and 503
// answers (never charged) are retried.
func (c *Client) Validate(ctx context.Context, email string, opts *ValidateOptions) (*ValidationResult, error) {
	body := map[string]any{"email": email}
	if opts != nil {
		if opts.IPAddress != "" {
			body["ip_address"] = opts.IPAddress
		}
		if opts.TimeoutSeconds != 0 {
			body["timeout"] = opts.TimeoutSeconds
		}
		if opts.Fresh != nil {
			body["fresh"] = *opts.Fresh
		}
	}
	data, err := encodeJSON(body)
	if err != nil {
		return nil, err
	}
	var out ValidationResult
	err = c.doJSON(ctx, &call{method: http.MethodPost, path: "/v1/validate", body: data, contentType: "application/json"}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Credits returns the balance, debt, pending credits and credit lots.
func (c *Client) Credits(ctx context.Context) (*Credits, error) {
	var out Credits
	if err := c.doJSON(ctx, &call{method: http.MethodGet, path: "/v1/credits"}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UsageParams are the optional arguments of Usage. The zero value sends none.
type UsageParams struct {
	// From and To are dates as YYYY-MM-DD (UTC).
	From string
	To   string
	// GroupBy is GroupByDay (server default) or GroupByKey.
	GroupBy UsageGroupBy
}

// Usage returns credit usage by day (default) or by API key.
func (c *Client) Usage(ctx context.Context, params *UsageParams) (*UsageResponse, error) {
	q := url.Values{}
	if params != nil {
		setQuery(q, "from", params.From)
		setQuery(q, "to", params.To)
		setQuery(q, "group_by", string(params.GroupBy))
	}
	var out UsageResponse
	if err := c.doJSON(ctx, &call{method: http.MethodGet, path: "/v1/usage", query: q}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Status returns the public service status (no credits).
func (c *Client) Status(ctx context.Context) (*ServiceStatus, error) {
	var out ServiceStatus
	if err := c.doJSON(ctx, &call{method: http.MethodGet, path: "/v1/status"}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---- plumbing ----

type call struct {
	method      string
	path        string
	query       url.Values
	body        []byte
	contentType string
	accept      string
	rangeHeader string
	// idempotencyKey is set by Bulk.Create only: the service makes one job per key, so the call may be sent again.
	idempotencyKey string
	// long marks a transfer (a file upload or a results download): its timeout is an idle timeout.
	long bool
	// passStatus is a non-2xx status that send returns as an answer instead of an error (Download reads the
	// Content-Range of a 416).
	passStatus int
}

// answer is a successful (2xx) response: body holds the whole body, or stream is open (and must be closed).
type answer struct {
	status int
	header http.Header
	// requestID is the X-Request-Id header, "" when it quotes the key or an address (headerRequestID)
	requestID string
	body      []byte
	stream    io.ReadCloser
}

func setQuery(q url.Values, key, value string) {
	if value != "" {
		q.Set(key, value)
	}
}

func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (c *Client) doJSON(ctx context.Context, cl *call, out any) error {
	ans, err := c.send(ctx, cl, false)
	if err != nil {
		return err
	}
	// every JSON answer of the API is an object; Unmarshal takes a null and leaves out empty, without an error
	if err := json.Unmarshal(ans.body, out); err != nil || !isObject(ans.body) {
		return &Error{
			Kind:      KindEmailValidation,
			Status:    ans.status,
			Code:      CodeUnexpectedResponse,
			Message:   msgNotJSON,
			RequestID: ans.requestID,
			// the decoder's error can quote a name from the body (UnmarshalTypeError.Field)
			Err: c.keyFreeCause(err),
		}
	}
	return nil
}

// isObject reports whether a valid JSON text is an object.
func isObject(body []byte) bool {
	return bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("{"))
}

func (c *Client) buildRequest(cl *call, timeout time.Duration) *Request {
	u := c.baseURL + cl.path
	if len(cl.query) > 0 {
		u += "?" + cl.query.Encode()
	}
	h := http.Header{}
	h.Set("Authorization", "Bearer "+c.apiKey)
	accept := cl.accept
	if accept == "" {
		accept = "application/json"
	}
	h.Set("Accept", accept)
	h.Set("User-Agent", c.userAgent)
	if cl.body != nil && cl.contentType != "" {
		h.Set("Content-Type", cl.contentType)
	}
	if cl.rangeHeader != "" {
		h.Set("Range", cl.rangeHeader)
	}
	if cl.idempotencyKey != "" {
		h.Set(idempotencyKeyHeader, cl.idempotencyKey)
	}
	return &Request{Method: cl.method, URL: u, Header: h, Body: cl.body, Timeout: timeout}
}

// send runs the retry loop. With stream, a 2xx answer (or one with cl.passStatus) is returned with its body open: the
// caller must close it, and each read is bounded by the idle timeout.
func (c *Client) send(ctx context.Context, cl *call, stream bool) (*answer, error) {
	timeout, err := c.timeoutFor(ctx)
	if err != nil {
		return nil, err
	}
	req := c.buildRequest(cl, timeout)
	long := cl.long || stream
	// Any request body may sit in the send buffer while the server already reads it, so it gets the drain allowance
	// (a JSON call with a large body, such as a list upload, too). For a transfer, the built-in transport reports
	// upload progress, and each progress allows the send buffer to drain; another transport gets size ÷ 128 KiB/s on
	// top of the idle timeout.
	var allowance, drain time.Duration
	if len(cl.body) > 0 {
		drain = drainAllowance(len(cl.body))
		if _, ours := c.transport.(*HTTPTransport); long && !ours {
			allowance = time.Duration(float64(len(cl.body)) / uploadRate * float64(time.Second))
		}
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, abortedError(err)
		}
		at := newAttempt(ctx, long, timeout, allowance, drain)
		at.keyFree = c.keyFreeCause
		attemptReq := *req
		attemptReq.Header = req.Header.Clone()
		attemptReq.progress = at.progress
		res, err := at.do(c.transport, &attemptReq)
		if err != nil && res != nil && res.Body != nil {
			_ = res.Body.Close() // a misbehaving transport returned both: never leak the body
		}
		if err == nil && res == nil {
			err = &TransportError{Err: fmt.Errorf("transport returned no response")}
		}
		var body []byte
		if err == nil {
			at.headersArrived()
			ok := res.StatusCode >= 200 && res.StatusCode < 300
			if ok && cl.accept == csvType && mediaType(res.Header) != csvType {
				_ = at.body(res.Body).Close() // unread
				at.close()
				return nil, c.notCSV(res)
			}
			if stream && (ok || (cl.passStatus != 0 && res.StatusCode == cl.passStatus)) {
				return &answer{status: res.StatusCode, header: res.Header, requestID: c.headerRequestID(res.Header), stream: at.body(res.Body)}, nil
			}
			b := at.body(res.Body)
			body, err = io.ReadAll(b)
			_ = b.Close()
		}
		at.close()

		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, abortedError(ctxErr)
			}
			if (cl.method == http.MethodGet || cl.idempotencyKey != "") && attempt < c.maxRetries {
				if err := c.pause(ctx, backoff(attempt)); err != nil {
					return nil, err
				}
				continue
			}
			return nil, at.failure(err)
		}

		if res.StatusCode >= 200 && res.StatusCode < 300 {
			return &answer{status: res.StatusCode, header: res.Header, requestID: c.headerRequestID(res.Header), body: body}, nil
		}
		apiErr := c.errorFromResponse(res.StatusCode, res.Header, body)
		// a 409 with Retry-After: the first upload with this Idempotency-Key is still being stored
		arriving := cl.idempotencyKey != "" && res.StatusCode == 409 && apiErr.RetryAfter != nil
		// a 429 or 503 of a proxy or gateway does not say whether the API got the request: like no answer
		ours := apiErr.Code != CodeUnexpectedResponse && strings.HasPrefix(apiErr.RequestID, "req_")
		repeatable := ours || cl.method == http.MethodGet || cl.idempotencyKey != ""
		unavailable := (res.StatusCode == 429 || res.StatusCode == 503) && apiErr.Code != CodeKeyDailyCap && repeatable
		if (arriving || unavailable) && attempt < c.maxRetries {
			wait := backoff(attempt)
			accept := wait <= c.maxRetryWait
			if apiErr.RetryAfter != nil {
				// Compared in seconds first: a huge Retry-After must not overflow time.Duration.
				accept = float64(*apiErr.RetryAfter) <= c.maxRetryWait.Seconds()
				wait = time.Duration(*apiErr.RetryAfter) * time.Second
			}
			if accept {
				if err := c.pause(ctx, wait); err != nil {
					return nil, err
				}
				continue
			}
		}
		return nil, apiErr
	}
}

// csvType is the media type of a results file, and the Accept header that asks for one.
const csvType = "text/csv"

// mediaType is the Content-Type in lower case without its parameters ("" when there is none).
func mediaType(h http.Header) string {
	t, _, _ := strings.Cut(h.Get("Content-Type"), ";")
	return strings.ToLower(strings.TrimSpace(t))
}

// notCSV is the error for a 2xx that is not CSV: a proxy's web page must never be taken for the results file.
func (c *Client) notCSV(res *Response) *Error {
	said := "another type" // any other header text is a stranger's and is not quoted
	switch t := mediaType(res.Header); t {
	case "":
		said = "no content type"
	case "text/html", "text/plain", "application/json":
		said = t
	}
	return &Error{
		Kind:      KindEmailValidation,
		Status:    res.StatusCode,
		Code:      CodeUnexpectedResponse,
		Message:   fmt.Sprintf("The API answered with something other than CSV (HTTP %d, %s).", res.StatusCode, said),
		RequestID: c.headerRequestID(res.Header),
	}
}

func abortedError(cause error) *Error {
	return &Error{Kind: KindConnection, Code: CodeAborted, Message: msgAborted, Err: cause}
}

func (c *Client) pause(ctx context.Context, d time.Duration) error {
	if err := c.sleep(ctx, d); err != nil {
		cause := ctx.Err()
		if cause == nil {
			cause = err
		}
		return abortedError(cause)
	}
	return nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// backoff is exponential with jitter: attempt 0 waits 0.25–0.5 s, 1 waits 0.5–1 s, 2 waits 1–2 s, capped at 4–8 s.
func backoff(attempt int) time.Duration {
	base := math.Min(8, 0.5*math.Pow(2, float64(attempt)))
	secs := base/2 + rand.Float64()*base/2
	return time.Duration(secs * float64(time.Second))
}

// sharesKey is true when text holds 12 or more characters of the API key in a row (a broken or hostile proxy in front
// of the API that quotes the Authorization header back): such a text never goes into an error.
func (c *Client) sharesKey(text string) bool {
	const run = 12
	if len(c.apiKey) < run {
		return strings.Contains(text, c.apiKey)
	}
	for i := 0; i+run <= len(c.apiKey); i++ {
		if strings.Contains(text, c.apiKey[i:i+run]) {
			return true
		}
	}
	return false
}

// quotesRequest is true when text holds the key (sharesKey) or an address (an @, or the %40 a URL has for it): a proxy
// in front of the API can answer with the request it saw, and an error's text ends in logs.
func (c *Client) quotesRequest(text string) bool {
	return strings.Contains(text, "@") || strings.Contains(text, "%40") || c.sharesKey(text)
}

// errCauseQuotedKey stands in for an error's cause whose text holds a run of the API key or an address (a status line,
// socket message or JSON name a broken or hostile proxy quoted the Authorization header into), so errors.Unwrap, %v and
// %+v never show the key.
var errCauseQuotedKey = errors.New("emailvalidation: the cause quoted the API key or an address")

// How many errors of a failure's chain a kept cause names, and how many bytes of each one's text.
const (
	causeDepth = 6
	causePart  = 300
)

// keyFreeCause is the cause an *Error keeps, for debugging: never cause itself, whose values a custom Transport fills
// (its error, or the library error it wraps, can hold the request it sent, Authorization header included, in fields
// an error tracker or a %+v of the chain prints). A *TransportError stays one (Timeout kept) around a description of
// its Err; any other error becomes that description alone. errors.Unwrap never reaches the original.
func (c *Client) keyFreeCause(cause error) error {
	if cause == nil {
		return nil
	}
	if te, ok := cause.(*TransportError); ok && te != nil {
		return &TransportError{Timeout: te.Timeout, Err: c.describedCause(te.Err)}
	}
	return c.describedCause(cause)
}

// describedCause is a new error naming each error of err's chain by its type and text (joined errors included, at
// most causeDepth of them), or a stand-in matching errCauseQuotedKey when that description, or the text kept of it,
// holds a run of the API key or an address. errors.Is still matches context.Canceled and context.DeadlineExceeded when
// err did.
func (c *Client) describedCause(err error) error {
	if err == nil {
		return nil
	}
	var parts []string
	visited := 0
	var walk func(e error)
	walk = func(e error) {
		for e != nil && visited < causeDepth {
			visited++
			// Invalid UTF-8 is replaced, never deleted: deleting could join the two halves of a run of the key.
			part := strings.ToValidUTF8(fmt.Sprintf("%T: %s", e, e.Error()), "\uFFFD")
			if len(parts) == 0 || parts[len(parts)-1] != part {
				parts = append(parts, part)
			}
			switch u := e.(type) {
			case interface{ Unwrap() []error }:
				for _, inner := range u.Unwrap() {
					walk(inner)
				}
				return
			case interface{ Unwrap() error }:
				e = u.Unwrap()
			default:
				return
			}
		}
	}
	walk(err)
	kept := &keptCause{
		canceled: errors.Is(err, context.Canceled),
		deadline: errors.Is(err, context.DeadlineExceeded),
	}
	if c.quotesRequest(strings.Join(parts, "\n")) {
		return kept.quotedKey()
	}
	for i, p := range parts {
		if len(p) > causePart {
			// p is valid UTF-8, so only a rune split at the cut can be invalid: drop that partial rune at the end, so
			// the kept text stays a prefix of the text checked above.
			cut := p[:causePart]
			for cut != "" && !utf8.ValidString(cut) {
				cut = cut[:len(cut)-1]
			}
			parts[i] = cut + "..."
		}
	}
	text := parts[0]
	if len(parts) > 1 {
		text += " (" + strings.Join(parts[1:], "; ") + ")"
	}
	// The text kept is checked as well, as it stands.
	if c.quotesRequest(text) {
		return kept.quotedKey()
	}
	kept.text = text
	return kept
}

// keptCause is the description describedCause keeps in place of an error: text only, and nothing to unwrap.
type keptCause struct {
	text     string
	canceled bool
	deadline bool
	quoted   bool
}

func (k *keptCause) Error() string { return k.text }

// quotedKey turns k into the stand-in for a description that quoted the key: errCauseQuotedKey's text, the context
// flags kept.
func (k *keptCause) quotedKey() *keptCause {
	k.text, k.quoted = errCauseQuotedKey.Error(), true
	return k
}

// Is matches the context errors the described error matched, so errors.Is(err, context.DeadlineExceeded) still holds,
// and errCauseQuotedKey when the description quoted the key.
func (k *keptCause) Is(target error) bool {
	return (k.canceled && target == context.Canceled) || (k.deadline && target == context.DeadlineExceeded) ||
		(k.quoted && target == errCauseQuotedKey)
}

// headerRequestID is the X-Request-Id header, or "" when it quotes the key or an address.
func (c *Client) headerRequestID(header http.Header) string {
	if id := header.Get("X-Request-Id"); !c.quotesRequest(id) {
		return id
	}
	return ""
}

func (c *Client) errorFromResponse(status int, header http.Header, body []byte) *Error {
	e := &Error{
		Kind:       kindForStatus(status),
		Status:     status,
		RequestID:  c.headerRequestID(header),
		RetryAfter: parseRetryAfter(header.Get("Retry-After"), c.now()),
	}
	var envelope struct {
		Error *struct {
			Code      any `json:"code"`
			Message   any `json:"message"`
			RequestID any `json:"request_id"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) == nil && envelope.Error != nil {
		if code, ok := envelope.Error.Code.(string); ok && isAPIErrorCode(code) {
			e.Code = ErrorCode(code)
			e.Message = code
			if msg, ok := envelope.Error.Message.(string); ok && !c.quotesRequest(msg) {
				e.Message = msg
			}
			if rid, ok := envelope.Error.RequestID.(string); ok && !c.quotesRequest(rid) {
				e.RequestID = rid
			}
			return e
		}
	}
	e.Code = CodeUnexpectedResponse
	e.Message = "Unexpected HTTP " + strconv.Itoa(status) + " from the API."
	return e
}

// parseRetryAfter reads Retry-After: digits are seconds; an HTTP date gives max(0, ceil(date - now)); anything
// else gives nil.
func parseRetryAfter(value string, now time.Time) *int {
	v := strings.TrimSpace(value)
	if v == "" {
		return nil
	}
	if isDigits(v) {
		n, err := strconv.Atoi(v)
		if err != nil {
			// Too many digits for an int: still a (very long) wait, which the client never accepts. Returning nil
			// here would fall back to a short backoff and retry instead.
			n = math.MaxInt
		}
		return &n
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return nil
	}
	secs := int(math.Ceil(at.Sub(now).Seconds()))
	secs = max(0, secs)
	return &secs
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
