# email-validation.org Go SDK

Official Go client for the [email-validation.org](https://email-validation.org) API: validate single addresses, read
credits, usage and service status, run bulk jobs (upload, wait, results, download with resume) and verify webhook
signatures. Standard library only (`net/http`, `encoding/json`, `crypto/hmac`); no dependencies. Needs Go 1.22 or
later; tested on Go 1.27.

Documentation: https://email-validation.org/docs/sdks/go/

### Links

- [Documentation](https://email-validation.org/docs/sdks/go/)
- [Repository](https://github.com/email-validation-dev/email-validation-go)

## Install

In a terminal (on Windows: PowerShell), make a project folder with its own Go module (any module path will do), then
add the SDK:

```bash
mkdir ev-quickstart
cd ev-quickstart
go mod init example.com/ev-quickstart
go get email-validation.org/go/emailvalidation
```

```go
import "email-validation.org/go/emailvalidation"
```

## Quick start

Save this as `main.go` in the folder:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"email-validation.org/go/emailvalidation"
)

func main() {
	client, err := emailvalidation.New(os.Getenv("EV_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}
	result, err := client.Validate(context.Background(), "accepted@sandbox.email-validation.org", nil) // free test address
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Status, result.Reason, result.Action) // valid accepted send
}
```

Create a key under [API keys](https://email-validation.org/app/api-keys/)
([quickstart step 1](https://email-validation.org/docs/quickstart/#key)). The code reads it from the `EV_API_KEY`
environment variable. In the same terminal, run the line for your system, paste the key and press Enter (the key does
not show). In Command Prompt (cmd.exe), run `set /p EV_API_KEY=` instead and paste the key: Command Prompt shows it as
you paste, so run `cls` afterwards to clear the screen.

```bash
# bash or zsh
read -rs EV_API_KEY && export EV_API_KEY
```

```powershell
# Windows PowerShell 5.1 and PowerShell 7 (this window only)
$env:EV_API_KEY = [Net.NetworkCredential]::new('', (Read-Host -AsSecureString)).Password
```

Then run it in the same terminal:
```bash
go run .
```

`result.Status` is one of five: `valid`, `invalid`, `catch_all`, `unknown` or `disposable`; `Reason` explains it and
`Action` says what to do. Create the client once and share it: it is safe for concurrent use. Keep the API key on the
server. `<reason>@sandbox.email-validation.org` addresses are free and answer that reason
(`emailvalidation.SandboxAddress(emailvalidation.ReasonCatchAll)`).

## Client options

```go
client, err := emailvalidation.New(apiKey,
	emailvalidation.WithBaseURL(emailvalidation.DefaultBaseURL), // or emailvalidation.EUBaseURL
	emailvalidation.WithTimeout(30*time.Second),                 // per attempt (default 30 s)
	emailvalidation.WithMaxRetries(2),                           // retries after the first attempt (default 2)
	emailvalidation.WithMaxRetryWait(10*time.Second),            // longest accepted wait before a retry (default 10 s)
	emailvalidation.WithHTTPClient(myHTTPClient),                // optional: your *http.Client
)
if err != nil {
	log.Fatal(err)
}
defer client.Close()
```

- `apiKey`: your secret key (`ev_live_…`), required, visible ASCII characters only (no whitespace).
- `WithBaseURL`: default `https://api.email-validation.org`. For EU data residency (validated and stored in the EU)
  pass `emailvalidation.EUBaseURL`, `https://api-eu.email-validation.org`; see
  https://email-validation.org/docs/eu-data-residency/.
- `WithTimeout` (default 30 s, must be > 0) bounds each attempt. For JSON calls it covers the whole attempt: connect,
  send and the full answer (a `Bulk.Create` with `Emails` gets `min(size, 4 MiB) ÷ 128 KiB/s` more for its list to
  leave the machine). For transfers (`Bulk.Create` with a `File`, `Bulk.Results`, `Bulk.ResultsStream`,
  `Bulk.Download`) it is an idle timeout: the attempt fails only when no byte was sent or received for that long, so a
  slow but progressing 100 MB upload or download is never cut.
- Request timeout: `emailvalidation.WithRequestTimeout(ctx, d)` replaces `WithTimeout` for the calls made with that
  context, with the same rules; if it expires, the error has code `timeout`.
- `WithMaxRetries` (default 2, negative means 0) and `WithMaxRetryWait` (default 10 s): see
  [Retries, timeouts and cancellation](#retries-timeouts-and-cancellation).
- Transport: `WithHTTPClient` or `WithTransport`, see [Bring your own HTTP client](#bring-your-own-http-client).

`New` returns an error wrapping `emailvalidation.ErrInvalidArgument` for an empty key, a key with anything but visible
ASCII characters, a base URL that does not start with `https://` (plain `http://` only to `localhost`, `127.0.0.1` or `[::1]`), or a timeout that is not positive. `client.Close()`
releases idle connections of the HTTP client the SDK created (never one you supplied). That client has its own
connections: a copy of `http.DefaultTransport`'s settings, never `http.DefaultTransport` itself, so `Close()` leaves
the connections of the rest of your program alone.

## Validate an address

```go
result, err := client.Validate(ctx, "accepted@sandbox.email-validation.org", &emailvalidation.ValidateOptions{
	IPAddress:      "203.0.113.7",              // the IP the person used when they gave you the address
	TimeoutSeconds: 10,                         // time the service may spend: 5–15 s (default 10)
	Fresh:          emailvalidation.Bool(true), // check again even if checked in the last 12 months
})
if err != nil {
	log.Fatal(err)
}
switch result.Action {
case emailvalidation.ActionSend, emailvalidation.ActionSendWithCaution:
	fmt.Println("keep", result.Email)
case emailvalidation.ActionRemove:
	fmt.Println("remove", result.Email)
case emailvalidation.ActionRetryLater:
	fmt.Println("check again later", result.Email)
}
```

Every method that calls the API takes a `context.Context` first; optional arguments are an options struct pointer (`nil` sends none).
A check costs 1 credit unless the result is `unknown` or answered locally (`result.CreditsUsed` is `0` or `1`). Spam
traps and frequent complainers are `valid` with the action `remove` (reason `spamtrap` / `complainer`). Nullable
fields are pointers (`nil` = JSON `null`), and times are the API's exact ISO 8601 UTC strings. A status, reason,
action or provider that this SDK version does not know yet is kept as its raw string, so decoding never fails on a
new value.

## Credits, usage and status

```go
credits, err := client.Credits(ctx) // Balance, Debt, Pending, Lots (soonest-expiring first)
if err != nil {
	log.Fatal(err)
}
usage, err := client.Usage(ctx, &emailvalidation.UsageParams{
	From: "2026-12-01", To: "2026-12-20", // YYYY-MM-DD, UTC, in the last 90 days
	GroupBy: emailvalidation.GroupByKey,  // GroupByDay (default) fills usage.Days, GroupByKey fills usage.Keys
})
if err != nil {
	log.Fatal(err)
}
status, err := client.Status(ctx) // Status and Components (Website, API, Bulk, SignIn, Payments, Support)
if err != nil {
	log.Fatal(err)
}
fmt.Println(credits.Balance, len(usage.Keys), status.Status)
```

## Bulk jobs

Each example below creates exactly one job and follows that job's id: copy one of them, not both (every `Create` is a
new job, and a job that starts uses credits).

```go
// from a list (sent as JSON, up to 100,000 addresses)
job, err := client.Bulk.Create(ctx, &emailvalidation.BulkCreateParams{
	Emails: []string{"accepted@sandbox.email-validation.org", "no_mailbox@sandbox.email-validation.org"},
})
if err != nil {
	log.Fatal(err)
}

job, err = client.Bulk.Wait(ctx, job.ID, &emailvalidation.WaitOptions{
	Interval:   5 * time.Second,  // default 5 s, at least 1 s
	Timeout:    30 * time.Minute, // default: no limit
	OnProgress: func(j *emailvalidation.BulkJob) { log.Println(j.Status, j.Processed) },
})
if err != nil {
	log.Fatal(err)
}
if job.Status != emailvalidation.BulkJobStatusCompleted {
	// failed, cancelled or expired; or still ready: it could not start, e.g. insufficient_credits (buy credits, then
	// client.Bulk.Start)
	code := emailvalidation.BulkJobErrorCode("-")
	if job.ErrorCode != nil {
		code = *job.ErrorCode
	}
	log.Fatalf("job %s: %s (%s)", job.ID, job.Status, code)
}

// the whole CSV in memory
// by status: a known spam trap is valid too, so mail only the rows whose ev_action is "send"
csv, err := client.Bulk.Results(ctx, job.ID, &emailvalidation.ResultsOptions{
	RowFilter: emailvalidation.FilterStatuses(emailvalidation.StatusValid, emailvalidation.StatusCatchAll),
})
if err != nil {
	log.Fatal(err)
}
fmt.Print(string(csv))

// or as a stream (close it)
stream, err := client.Bulk.ResultsStream(ctx, job.ID, nil)
if err != nil {
	log.Fatal(err)
}
_, err = io.Copy(os.Stdout, stream)
stream.Close()
if err != nil {
	log.Fatal(err)
}

// or straight into a file: after a failure, the same call resumes this job's partial file
size, err := client.Bulk.Download(ctx, job.ID, "results-"+job.ID+".csv", nil)
if err != nil {
	log.Fatal(err) // the file at that path is unchanged; call Download again to resume
}
fmt.Println(size, "bytes")
```

Or from a file (CSV, or one address per line with `ContentType: emailvalidation.ContentTypeText`), up to 100 MB: any
`io.Reader` works, an `*os.File`, a `*bytes.Reader`, a `*strings.Reader` or a stream. Here the job is created with
`Start: false`, is analyzed first and then waits in `ready`: call `Start` once it is `ready` (a start while it is still
`analyzing` answers `409`), then `Wait`; then fetch the results as above:

```go
f, err := os.Open("contacts.csv")
if err != nil {
	log.Fatal(err)
}
defer f.Close()
job, err := client.Bulk.Create(ctx, &emailvalidation.BulkCreateParams{
	File: f, ColumnName: "email", HasHeader: emailvalidation.Bool(true),
	Start: emailvalidation.Bool(false), // you start it yourself, in the next example
})
if err != nil {
	log.Fatal(err)
}

// Start: false: the job is analyzed first, and a start before it is ready answers 409. Poll until it is ready.
deadline := time.Now().Add(10 * time.Minute)
for job.Status == emailvalidation.BulkJobStatusAnalyzing && time.Now().Before(deadline) {
	time.Sleep(5 * time.Second)
	if job, err = client.Bulk.Get(ctx, job.ID); err != nil {
		log.Fatal(err)
	}
}
if job.Status != emailvalidation.BulkJobStatusReady {
	log.Fatalf("not ready: %s", job.Status) // still analyzing at the deadline, or failed
}

if job.UniqueEmails != nil {
	fmt.Println(job.ID+":", *job.UniqueEmails, "addresses to check")
}
```

Stop here and look at the number: nothing has started, and nothing is charged yet. Starting a list of your own spends
credits, at most one for each address counted. To start it, use the id printed above:

```go
id := "job_3Fv8QpL2xM7nC1rT9kW4yB" // the id printed above
if _, err := client.Bulk.Start(ctx, id); err != nil {
	log.Fatal(err)
}
job, err := client.Bulk.Wait(ctx, id, nil)
if err != nil {
	log.Fatal(err)
}
fmt.Println(job.Status)
```

- `Create` takes exactly one of `Emails` or `File`. A `File` is read into memory once and sent with its length (the
  API refuses chunked uploads; a retry re-sends the same bytes). Options: `ColumnIndex` (1-based) or `ColumnName`,
  `HasHeader`, `Start` and `WebhookEndpointID`. Bulk calls need a key with the `bulk` scope.
- `Wait` returns the job once it is `completed`, `failed`, `cancelled` or `expired`, or once it is `ready` with an
  `ErrorCode` (its start was refused, e.g. `insufficient_credits`: buy credits, then call `Start`). A job created
  with `Start: emailvalidation.Bool(false)` is analyzed first and then stays in `ready` until you call `Start`: call
  `Start` once it is `ready` (not while it is still `analyzing`: that answers `409`), then `Wait`. If the wait
  reaches `Timeout`, `Wait` returns a `ConnectionError` with code `timeout`.
- Results: `RowFilter` is `[]emailvalidation.ResultsFilter{emailvalidation.ResultsFilterAll}`, one status or
  several (`FilterStatuses(...)`); an empty list, `ResultsFilterAll` inside a list and names that are not one of the
  five statuses (status names retired before 1.0 included) are refused before sending. The 1.0.0 field
  `Filter []Status` (with `FilterAll`) still works as it did, an empty list meaning every row; set one of the two, not
  both. `Columns` is `ColumnsOriginal` (default) or `ColumnsEmailOnly`; `EscapeFormulas` defaults to true on the
  server.
- `Range` (e.g. `"bytes=0-1048575"`) fetches one part of the file. The API serves parts only for every row (or
  `valid`, `invalid` or `unknown` alone with `EscapeFormulas: emailvalidation.Bool(false)`) and `ColumnsOriginal`; other shapes return an
  `InvalidRequestError` (and the body is closed unread) instead of the whole file. Resuming by hand, keep one partial
  file per job and shape (never the finished file itself), check that the `Content-Range` starts at its size, and move
  it onto its final path at the end, as `Download` does.
- `Download(ctx, jobID, path, *DownloadOptions)` streams the CSV into the partial file
  `<path>.<job id>.<shape>.part` beside `path` (e.g. `results.csv.job_….all-original-escaped.part`; the shape is the
  filter, columns and escaping) and moves it onto `path` when complete, then returns its size. A file already at
  `path` is replaced only then: it is never read or appended to, and stays as it was if the call fails, so the same
  path can be reused across jobs. A failure part-way keeps the partial file, and the next call resumes it
  (`Range: bytes=<size>-`, appended; already complete: moved after one request); `Resume` continues only that job's
  own partial file of the same shape, never the file at `path`, and `Resume: emailvalidation.Bool(false)` starts it
  again. Only the resumable shape above resumes; other shapes always download from the start. A second call after
  success downloads the file again. Run one download per path at a time. A symbolic link at `path` is
  followed (its target is replaced), and the file keeps its permissions (not on Windows). A directory or other
  non-file at `path` is refused before any request. The partial file is readable only by its owner (so is a new
  file at `path`), and a symbolic link or other non-file at its name is refused before any request. A 206 that does not continue the partial file is an
  `EmailValidationError` (code `unexpected_response`); call again with `Resume: emailvalidation.Bool(false)` to start
  over. Leftover `*.part` files of other jobs or options beside `path` can be deleted. A file that cannot be
  opened, written or moved is an `InvalidRequestError` (status 0) whose `Err` is the os error
  (`errors.Is(err, fs.ErrPermission)` works).
- A malformed job id is refused before any request (`InvalidRequestError`, status 0, code `invalid_request`).

## Handle errors

```go
_, err := client.Validate(ctx, address, nil)
var apiErr *emailvalidation.Error
switch {
case err == nil:
	fmt.Println("ok")
case errors.Is(err, emailvalidation.ErrInsufficientCredits):
	// buy credits (nothing was charged)
case errors.Is(err, emailvalidation.ErrRateLimited):
	if errors.As(err, &apiErr) && apiErr.RetryAfter != nil {
		log.Printf("retry in %d s", *apiErr.RetryAfter)
	}
case errors.As(err, &apiErr):
	log.Println(apiErr.Kind, apiErr.Status, apiErr.Code, apiErr.RequestID)
}
```

Every API call returns an `*emailvalidation.Error`. Branch on its kind (`errors.Is` with a sentinel, or `Kind`) or on
its `Code`, never on the message. Fields: `Kind`, `Status` (HTTP status, `0` when no answer arrived), `Code`,
`Message` (for people; may change), `RequestID` (quote it to support; `""` when absent), `RetryAfter` (`*int`
seconds) and `Err` (the cause, for `errors.Unwrap`). Its string form shows the kind, status, code, request id and
message.

| Kind (sentinel) | When | Codes |
|---|---|---|
| `KindInvalidRequest` (`ErrInvalidRequest`) | 400, 411, 413, other 4xx, refused before sending (status 0), range answered without 206 | `invalid_request`, `length_required`, `payload_too_large` |
| `KindAuthentication` (`ErrAuthentication`) | 401 | `unauthorized` |
| `KindInsufficientCredits` (`ErrInsufficientCredits`) | 402 (nothing charged) | `insufficient_credits` |
| `KindPermissionDenied` (`ErrPermissionDenied`) | 403 | `forbidden`, `forbidden_origin` |
| `KindNotFound` (`ErrNotFound`) | 404 | `not_found` |
| `KindConflict` (`ErrConflict`) | 409 | `conflict` |
| `KindRateLimit` (`ErrRateLimited`) | 429 | `rate_limited`, `abuse_throttled`, `key_daily_cap` |
| `KindServiceUnavailable` (`ErrServiceUnavailable`) | 503 | `service_unavailable`, `upstream_capacity` |
| `KindServer` (`ErrServer`) | 500, other 5xx, any other non-2xx (e.g. a redirect, which is never followed) | `internal_error` |
| `KindConnection` (`ErrConnection`) | no answer, timed out, cancelled, `Bulk.Wait` deadline | `connection_error`, `timeout`, `aborted` |
| `KindEmailValidation` (`ErrUnexpectedResponse`) | a 2xx answer that is not a JSON object | `unexpected_response` |

A response without the API's error envelope, or with an unknown error code, gets code `unexpected_response` and the message
`Unexpected HTTP <status> from the API.` Wrong arguments (both or neither of `Emails` and `File`, an unknown
`ContentType` or results filter, a request timeout that is not positive) return an error wrapping
`emailvalidation.ErrInvalidArgument` before any request. Errors while reading a results stream are `*Error` too.

## Retries, timeouts and cancellation

- The API's `429` and `503` answers are never charged, so they are retried for every method, `POST` included, up to
  `WithMaxRetries` times (default 2). The wait is `Retry-After` (seconds or an HTTP date) when the answer has one,
  otherwise exponential backoff with jitter (0.25–0.5 s, then 0.5–1 s, 1–2 s, … capped at 4–8 s). A wait longer than
  `WithMaxRetryWait` (default 10 s) ends the call with the error instead. `key_daily_cap` is never retried (it resets
  the next day).
- A `429` or `503` of something in between (a proxy, a gateway) does not say whether the API got the request: after it
  only a read, and a list with its `Idempotency-Key`, are sent again. A check sent twice could be charged twice.
  Starting a list again yourself is safe: a list that has begun is returned as it is and charged once, so do not cancel
  it because of such an answer.
- Results are taken only from an answer that says `text/csv`. A web page in its place (a company proxy, the sign-in page
  of a hotel network) is an error that names the status and the type, and an older results file stays as it was. If you
  put an HTTP client of your own into the SDK, it has to pass the answer's `Content-Type` on: without it, results are
  refused.
- A request that got no answer (network failure or timeout) is retried only for `GET` and `Bulk.Create`. A
  `Validate`, bulk start or cancel is never sent again after no answer, because it may already have been charged or
  applied; the SDK is the only place a request is repeated (`net/http` does not resend a `POST` or `DELETE` of the SDK
  by itself, and a test proves it). A results stream or download is never retried once a byte reached you; `Download`
  resumes on the next call.
- `Bulk.Create` sends an `Idempotency-Key`, the same on every attempt of one call, so a list whose answer was lost is
  sent again and still makes one job, charged once. That key is random and ends with the call. **If your program may
  run twice** (a cron job, a queue, a restart), pass your own `IdempotencyKey` (a `*string`), the same for the same
  list, such as the SHA-256 of the file: within 24 hours the API answers with the first job, also when that one failed
  or was canceled. The API does not compare the content: another list of the same size under the same key gets the
  first job. The same key with another size, type or option is an error of `KindConflict`. A conflict with a
  `Retry-After` means the first upload is still being stored: look for its job before you send the list without that
  key.
- A `Bulk.Create` that still ends in a `ConnectionError` of code `timeout` or `connection_error`, or is cancelled (code
  `aborted`: its context was cancelled or its deadline passed), may still have created the job: the service can
  receive the whole list after the SDK stopped waiting, and unless you set `Start` to false that job runs and is
  charged. Call it again with the same key of your own. Without one, before you upload the list again, look for the job
  under **Bulk lists** in the dashboard (jobs created through the API are listed there too, as "Untitled list" with
  their upload time). A webhook cannot tell you: a job created through the API sends `bulk.completed` / `bulk.failed`
  only to the endpoint you passed as `WebhookEndpointID`, and only when the job ends.
- Nothing else is retried (400–428, 500, 502, 504, …). Retries re-send the same bytes.
- Timeouts: `WithTimeout` (default 30 s) bounds each attempt, not the whole call: the whole attempt for JSON calls,
  an idle timeout for transfers (no byte for that long, during the upload, while waiting for the answer and during
  each read; no timer runs while you are busy between two reads of a stream). The SDK enforces both itself, so a
  transport that ignores the context cannot hang a call. `WithRequestTimeout(ctx, d)` changes the timeout for one
  call. The kernel buffers part of an upload before it leaves the machine, so while the upload runs and while the
  answer is awaited after its last byte the idle bound is `timeout + min(size, 4 MiB) ÷ 128 KiB/s` (at most 32 s
  more); a `Bulk.Create` with `Emails` gets that same sum as its whole-attempt bound. The `TimeoutSeconds` of `Validate` (5–15 s) is the time the service may spend; keep the client timeout a few
  seconds above it.
- Cancellation: cancelling the context (or its own deadline passing) stops the call at once, during a request, a
  retry or poll wait, or a stream read, with a `ConnectionError` of code `aborted`; `errors.Is(err, context.Canceled)`
  (or `context.DeadlineExceeded`) also holds. A cancelled call is never retried.

## Verify webhooks

```go
http.HandleFunc("/webhooks/email-validation", func(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20)) // the raw body, at most 1 MB, before any JSON parsing
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	event, err := emailvalidation.VerifyWebhook(body, r.Header, os.Getenv("EV_WEBHOOK_SECRET"), nil)
	if err != nil {
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}
	// Deduplicate on r.Header.Get("webhook-id"): retries reuse it.
	switch event.Type {
	case emailvalidation.WebhookBulkCompleted, emailvalidation.WebhookBulkFailed:
		data, err := event.BulkData() // JobID, Status, Processed, CreditsCharged, Counts, ErrorCode
		if err == nil {
			log.Println(data.JobID, data.Status)
		}
	case emailvalidation.WebhookCreditsLow: // event.CreditsLowData(): Balance, Threshold
	case emailvalidation.WebhookCreditsExpiring: // event.CreditsExpiringData(): Credits, ExpiresAt
	case emailvalidation.WebhookTest: // "Send test" in the dashboard
	}
	w.WriteHeader(http.StatusNoContent)
})
```

Pass the raw body and the headers: `r.Header`, or `emailvalidation.HeadersFromMap(m)` for a `map[string]string`
(from a framework or a queue message). Header names are case-insensitive. Several values of one header are joined with a
space, and signatures joined with `, ` still verify. Deliveries follow the Standard Webhooks scheme (`webhook-id`,
`webhook-timestamp`, `webhook-signature`, HMAC-SHA256 with your `whsec_…` secret, compared in constant time). The
timestamp must be within `DefaultWebhookTolerance` (5 minutes) of now (`WebhookOptions.Tolerance`;
`WebhookOptions.Now` for tests). Failures return a `*emailvalidation.WebhookVerificationError` whose message is one
of: `Missing webhook headers.`, `Invalid webhook timestamp.`, `Webhook timestamp is outside the allowed tolerance.`,
`Missing webhook secret.`, `The webhook secret is not valid (expected whsec_ followed by base64).`,
`No webhook signature matched.`, `The webhook body is not JSON.` (the body must be a JSON object).

Deduplicate on the `webhook-id` header (retries reuse it) and answer 2xx quickly. `SignWebhook` builds a signature
for testing your endpoint locally.

## Constants

`Statuses`, `Reasons`, `ReasonsByStatus`, `ReasonInfo` (status and action of every reason), `Actions`,
`SMTPProviders`, `BulkJobStatuses`, `TerminalBulkJobStatuses`, `BulkJobErrorCodes`, `ErrorCodes`,
`ClientErrorCodes`, `WebhookEvents`, `DefaultBaseURL`, `EUBaseURL`, `SandboxDomain`, `DefaultTimeout`,
`DefaultMaxRetries`, `DefaultMaxRetryWait`, `DefaultWebhookTolerance` (300 s), `Version`, the typed constants
(`StatusValid`, `ReasonAccepted`, `ActionSend`, `SMTPProviderGoogle`, `BulkJobStatusCompleted`, `CodeRateLimited`,
`ResultsFilterAll`, `FilterAll`, …), `IsStatus`, `IsReason`, `FilterStatuses` and `SandboxAddress`. The lists are shared: do not modify
them.

## Bring your own HTTP client

Without `WithHTTPClient` and `WithTransport` the SDK sends through an `http.Transport` of its own, copied from
`http.DefaultTransport`'s settings (the proxy from the environment, the timeouts) when `New` runs; a setting put on
`http.DefaultTransport` later is not used. Each client keeps its own idle connections until `Close()`: create one
client, share it, and close it at the end. If your program replaced `http.DefaultTransport` (a tracing or retrying
wrapper, or a test double), the SDK does not go through it: pass it in a client of yours to have it used, and in
tests give the client a transport (`WithTransport`), or the calls reach the real API.
`WithHTTPClient(&http.Client{})` sends through `http.DefaultTransport` itself.

`WithHTTPClient(*http.Client)` sends through your client (proxies, custom TLS). The SDK uses a copy, so it can turn
off redirects without changing yours, and it never closes your client. Two settings of that client work against the SDK:

- Leave `http.Client.Timeout` at zero. It caps the whole exchange, so it cuts a slow but progressing upload or
  download that the SDK's idle timeout lets finish; use `WithTimeout` or `WithRequestTimeout` instead.
- Its `Transport` (the `RoundTripper`) must not retry by itself. The SDK sets `GetBody` on every request with a body,
  so a retrying `RoundTripper` can send a `Validate`, bulk upload, start or cancel again after the connection failed,
  although it may already have been charged or applied. Let the SDK do the retries.

To replace the HTTP stack entirely, implement `Transport` (`Do(ctx context.Context, req *Request) (*Response,
error)`) and pass it with `WithTransport`:

```go
// loggingTransport wraps the default transport. Request's string form hides the key and the body.
type loggingTransport struct {
	next emailvalidation.Transport
}

func (t loggingTransport) Do(ctx context.Context, req *emailvalidation.Request) (*emailvalidation.Response, error) {
	log.Println("sending", req) // Request{POST https://api.email-validation.org/v1/validate, headers and body hidden}
	return t.next.Do(ctx, req)
}

func newClient() (*emailvalidation.Client, error) {
	return emailvalidation.New(os.Getenv("EV_API_KEY"),
		emailvalidation.WithTransport(loggingTransport{next: emailvalidation.NewHTTPTransport(nil)}))
}
```

`Request` has `Method`, `URL`, `Header`, `Body` and `Timeout`. Return a `*Response` for any HTTP answer (do not
follow redirects), or a `*TransportError` (`Timeout: true` for a timeout) when no answer arrived. Send `Body` with
its length (the API refuses chunked uploads) and honour `ctx`. A transport other than the built-in one cannot report
upload progress, so an upload through it gets `timeout + size ÷ 128 KiB/s` before the idle rules apply.

## Privacy

The API key is sent only in the `Authorization` header, never in a URL. It never appears in the string or debug
form of the client, a `Request` or an error (every `fmt` verb is covered), and errors never contain the request body
or the checked address. The SDK writes nothing to stdout or stderr and sends no telemetry.

## Licence

MIT, see `LICENSE`.
