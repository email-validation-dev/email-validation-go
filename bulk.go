package emailvalidation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// BulkService runs bulk jobs: client.Bulk.Create, Get, Start, Cancel, Wait, Results, ResultsStream and Download.
// Bulk calls need a key with the bulk scope.
type BulkService struct {
	c *Client
}

// String hides the client's internals.
func (b *BulkService) String() string { return "emailvalidation.BulkService{}" }

var jobIDPattern = regexp.MustCompile(`\Ajob_[0-9A-Za-z]{22}\z`)

func jobPath(id, suffix string) (string, error) {
	if !jobIDPattern.MatchString(id) {
		return "", &Error{Kind: KindInvalidRequest, Code: CodeInvalidRequest, Message: msgBadJobID}
	}
	return "/v1/bulk/" + id + suffix, nil
}

// BulkCreateParams describes a new job: exactly one of Emails or File, plus options.
type BulkCreateParams struct {
	// Emails is a list of addresses, sent as JSON (up to 100,000 addresses / 4 MB). A non-nil empty slice counts
	// as given.
	Emails []string
	// File is a CSV file or one address per line (up to 100 MB): an *os.File, a *bytes.Reader, a
	// *strings.Reader or any other reader. It is read into memory once before sending, because the API needs a
	// known length and retries re-send the same bytes. The upload's timeout is an idle timeout (WithTimeout).
	File io.Reader
	// ContentType of File: ContentTypeCSV (default) or ContentTypeText.
	ContentType string
	// ColumnIndex is the 1-based index of the address column (0 = detect). Set at most one of ColumnIndex and
	// ColumnName.
	ColumnIndex int
	// ColumnName is the header name of the address column ("" = detect).
	ColumnName string
	// HasHeader says whether the first row is a header (nil = detect).
	HasHeader *bool
	// Start set to false keeps the job in ready after analysis until you call Start (nil = server default, true).
	Start *bool
	// WebhookEndpointID is a registered webhook endpoint to notify when the job ends.
	WebhookEndpointID string
	// IdempotencyKey is your own key for this list, 1 to 255 visible ASCII characters without spaces: use the same key
	// for the same list, such as the SHA-256 of the file, and a second run of your program gets the first job instead of
	// a second one. nil = a new random key for this call, which protects only the call's own retries.
	IdempotencyKey *string
}

// listKey is the caller's Idempotency-Key, checked (a line break would add a header), or a new random one.
func listKey(given *string) (string, error) {
	if given == nil {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		return hex.EncodeToString(b), nil
	}
	valid := len(*given) >= 1 && len(*given) <= 255
	for i := 0; valid && i < len(*given); i++ {
		valid = (*given)[i] >= '!' && (*given)[i] <= '~'
	}
	if !valid {
		return "", argError("IdempotencyKey must be 1 to 255 visible ASCII characters without spaces")
	}
	return *given, nil
}

// Create creates a job from a list or a file and returns it (status analyzing). It sends an Idempotency-Key, the same
// on every attempt of the call, so a list sent again after a lost answer makes no second job. With Emails it sends
// JSON even for one address. File is read to its end before anything is sent; if reading fails, nothing is sent and the
// error is an *Error (KindInvalidRequest, status 0) whose Err is the reader's error.
func (b *BulkService) Create(ctx context.Context, params *BulkCreateParams) (*BulkJob, error) {
	if params == nil || (params.Emails == nil) == (params.File == nil) {
		return nil, argError("pass exactly one of Emails or File")
	}
	contentType := params.ContentType
	if contentType == "" {
		contentType = ContentTypeCSV
	}
	if contentType != ContentTypeCSV && contentType != ContentTypeText {
		return nil, argError("ContentType must be text/csv or text/plain")
	}
	if params.ColumnIndex != 0 && params.ColumnName != "" {
		return nil, argError("set at most one of ColumnIndex and ColumnName")
	}
	key, err := listKey(params.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if params.ColumnIndex != 0 {
		q.Set("column", strconv.Itoa(params.ColumnIndex))
	}
	setQuery(q, "column", params.ColumnName)
	if params.HasHeader != nil {
		q.Set("has_header", strconv.FormatBool(*params.HasHeader))
	}
	if params.Start != nil {
		q.Set("start", strconv.FormatBool(*params.Start))
	}
	setQuery(q, "webhook_endpoint_id", params.WebhookEndpointID)

	cl := &call{method: http.MethodPost, path: "/v1/bulk", query: q, idempotencyKey: key}
	if params.Emails != nil {
		data, err := encodeJSON(map[string][]string{"emails": params.Emails})
		if err != nil {
			return nil, err
		}
		cl.body, cl.contentType = data, "application/json"
	} else {
		data, err := io.ReadAll(params.File)
		if err != nil {
			// an *Error like every other failure of a call; errors.Is and errors.As still reach the reader's error
			return nil, &Error{Kind: KindInvalidRequest, Code: CodeInvalidRequest, Message: msgFileUnread, Err: err}
		}
		if data == nil {
			data = []byte{}
		}
		cl.body, cl.contentType, cl.long = data, contentType, true
	}
	return b.job(ctx, cl)
}

func (b *BulkService) job(ctx context.Context, cl *call) (*BulkJob, error) {
	var out BulkJob
	if err := b.c.doJSON(ctx, cl, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Get returns a job. A malformed id fails before any request (KindInvalidRequest, status 0).
func (b *BulkService) Get(ctx context.Context, jobID string) (*BulkJob, error) {
	p, err := jobPath(jobID, "")
	if err != nil {
		return nil, err
	}
	return b.job(ctx, &call{method: http.MethodGet, path: p})
}

// Start starts a job in ready; credits are held now.
func (b *BulkService) Start(ctx context.Context, jobID string) (*BulkJob, error) {
	p, err := jobPath(jobID, "/start")
	if err != nil {
		return nil, err
	}
	return b.job(ctx, &call{method: http.MethodPost, path: p})
}

// Cancel cancels a job; unused credits are returned.
func (b *BulkService) Cancel(ctx context.Context, jobID string) (*BulkJob, error) {
	p, err := jobPath(jobID, "")
	if err != nil {
		return nil, err
	}
	return b.job(ctx, &call{method: http.MethodDelete, path: p})
}

// ResultsOptions are the optional arguments of Results and ResultsStream. The zero value sends none.
type ResultsOptions struct {
	// RowFilter selects the rows: []ResultsFilter{ResultsFilterAll}, one status or several
	// (FilterStatuses(StatusValid, StatusCatchAll), joined with commas). nil = server default (all). An empty list,
	// ResultsFilterAll inside a list, and anything that is not one of the five statuses (status names retired
	// before 1.0 included) are refused before sending, with an error wrapping ErrInvalidArgument.
	// Set RowFilter or Filter, not both (both is refused the same way). Since 1.1.0.
	RowFilter []ResultsFilter
	// Filter is the 1.0.0 form, kept as it was: FilterAll, one status or several statuses (joined with commas).
	// nil or empty = server default (all). A name that is not FilterAll or one of the five statuses is refused
	// before sending. Prefer RowFilter, which also refuses an empty list and FilterAll inside a list.
	Filter []Status
	// Columns is ColumnsOriginal (server default: every column of your file) or ColumnsEmailOnly.
	Columns ResultsColumns
	// EscapeFormulas neutralises spreadsheet formulas in your own cells (nil = server default, true).
	EscapeFormulas *bool
	// Range is a byte range of the full file, e.g. "bytes=0-1048575", to resume a download. Use Filter all (or
	// valid, invalid or unknown alone with EscapeFormulas false) and Columns original: other shapes cannot be served in parts and fail
	// with KindInvalidRequest instead of returning the whole file, so appended parts never duplicate data.
	Range string
}

func (o *ResultsOptions) query() (url.Values, error) {
	q := url.Values{}
	if o == nil {
		return q, nil
	}
	f, err := filterParam(o.RowFilter, o.Filter)
	if err != nil {
		return nil, err
	}
	setQuery(q, "filter", f)
	setQuery(q, "columns", string(o.Columns))
	if o.EscapeFormulas != nil {
		q.Set("escape_formulas", strconv.FormatBool(*o.EscapeFormulas))
	}
	return q, nil
}

// filterParam gives the filter query value ("" = none) of RowFilter or the 1.0.0 Filter.
func filterParam(rows []ResultsFilter, legacy []Status) (string, error) {
	switch {
	case rows != nil && legacy != nil:
		return "", argError("set RowFilter or Filter, not both")
	case rows != nil:
		return filterQuery(rows)
	}
	// The 1.0.0 rules, unchanged: empty means all rows, and only names outside "all" and the statuses are refused.
	parts := make([]string, len(legacy))
	for i, f := range legacy {
		if f != FilterAll && !IsStatus(string(f)) {
			return "", argError(fmt.Sprintf("unknown results filter %q", string(f)))
		}
		parts[i] = string(f)
	}
	return strings.Join(parts, ","), nil
}

// filterQuery checks a RowFilter: ResultsFilterAll alone, one status, or a non-empty list of statuses.
func filterQuery(filter []ResultsFilter) (string, error) {
	if len(filter) == 0 {
		return "", argError("the results filter is an empty list (leave it nil for all rows)")
	}
	parts := make([]string, len(filter))
	for i, f := range filter {
		switch {
		case f == ResultsFilterAll && len(filter) == 1:
		case f == ResultsFilterAll:
			return "", argError(`the results filter "all" cannot be combined with statuses`)
		case !IsStatus(string(f)):
			return "", argError(fmt.Sprintf("unknown results filter %q (use ResultsFilterAll or the five statuses)", string(f)))
		}
		parts[i] = string(f)
	}
	return strings.Join(parts, ","), nil
}

func rangeRefused(ans *answer) *Error {
	return &Error{
		Kind:      KindInvalidRequest,
		Status:    ans.status,
		Code:      CodeInvalidRequest,
		Message:   msgRangeRefused,
		RequestID: ans.requestID,
	}
}

// ResultsStream downloads the result CSV (UTF-8) of a completed job as a stream. Close it when done. Each read
// waits at most the client timeout (WithTimeout, or WithRequestTimeout) for data; no timer runs between reads, so the
// download is never cut while it progresses. Read errors are *Error (timeout, connection_error, or aborted when ctx
// is cancelled). With Range, an answer other than 206 is refused and its body closed unread.
func (b *BulkService) ResultsStream(ctx context.Context, jobID string, opts *ResultsOptions) (io.ReadCloser, error) {
	p, err := jobPath(jobID, "/results")
	if err != nil {
		return nil, err
	}
	q, err := opts.query()
	if err != nil {
		return nil, err
	}
	cl := &call{method: http.MethodGet, path: p, query: q, accept: csvType, long: true}
	if opts != nil {
		cl.rangeHeader = opts.Range
	}
	ans, err := b.c.send(ctx, cl, true)
	if err != nil {
		return nil, err
	}
	if cl.rangeHeader != "" && ans.status != http.StatusPartialContent {
		_ = ans.stream.Close()
		return nil, rangeRefused(ans)
	}
	return ans.stream, nil
}

// Results downloads the whole result CSV (UTF-8 bytes, unchanged), with the same idle timeout as ResultsStream.
// For large files prefer ResultsStream or Download.
func (b *BulkService) Results(ctx context.Context, jobID string, opts *ResultsOptions) ([]byte, error) {
	stream, err := b.ResultsStream(ctx, jobID, opts)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	return io.ReadAll(stream) // read errors are already *Error
}

// DownloadOptions are the optional arguments of Download. The zero value downloads every row, resuming this job's
// partial file.
type DownloadOptions struct {
	// RowFilter, Columns and EscapeFormulas are as in ResultsOptions.
	RowFilter      []ResultsFilter
	Columns        ResultsColumns
	EscapeFormulas *bool
	// Resume continues this job's own partial file, <path>.<job id>.<shape>.part (nil = true); it never reads the
	// file at path. Set Bool(false) to download again from the start.
	Resume *bool
}

// Download streams the result CSV of a completed job into the file at path and returns its size in bytes; the body
// is never held whole in memory. The download goes into the partial file <path>.<job id>.<shape>.part beside path
// (the shape is the filter, columns and escaping: results.csv.job_….all-original-escaped.part for the defaults),
// which is moved onto path once complete. A file already at path is replaced only then, is never read or appended
// to, and is left as it was when the call fails, so one path can be reused across jobs; it keeps its permission bits
// (not on Windows). A symbolic link at path is followed: its target is replaced and the partial file sits beside it.
// A directory or other non-file at path is a file error before any request. The partial file is readable only by its
// owner (so is a new file at path), and a symbolic link or other non-file at its name is a file error before any
// request. Run one download per destination at a time.
//
// When this job's partial file of the same shape has bytes and Resume is not false, Download asks only for the rest
// (Range: bytes=<size>-) and appends it; a partial file that is already complete is moved after one request. Only
// RowFilter nil or ResultsFilterAll (or valid, invalid or unknown alone with EscapeFormulas false) with Columns
// original can be resumed: other shapes always download from the start, and delete their partial file when the call
// fails. A failure part-way keeps the partial file: call Download again to resume. A second call after success
// downloads the file again. A 206 answer that does not continue the partial file is an *Error of KindEmailValidation
// with code unexpected_response; the same call fails the same way again, so call again with Resume Bool(false) to start over.
// Every error is an *Error: a file that cannot be read, opened, written or moved gives
// KindInvalidRequest (status 0) whose Err is the os error (errors.Is and errors.As reach it).
func (b *BulkService) Download(ctx context.Context, jobID, path string, opts *DownloadOptions) (n int64, err error) {
	p, err := jobPath(jobID, "/results")
	if err != nil {
		return 0, err
	}
	var o DownloadOptions
	if opts != nil {
		o = *opts
	}
	q, err := (&ResultsOptions{RowFilter: o.RowFilter, Columns: o.Columns, EscapeFormulas: o.EscapeFormulas}).query()
	if err != nil {
		return 0, err
	}
	if path, err = destination(path); err != nil {
		return 0, err
	}
	// The job id is checked and the shape key is built from checked options, so the name stays beside path.
	part := &partFile{name: path + "." + jobID + "." + shapeKey(&o) + ".part"}
	found, err := lstatPart(part.name) // before any request: a link or other non-file there is a file error
	if err != nil {
		return 0, err
	}
	canResume := resumable(&o)
	if !canResume {
		defer func() {
			if err != nil {
				_ = os.Remove(part.name) // best effort: a partial file of this shape can never be continued
			}
		}()
	}
	var size int64
	if found != nil && found.Size() > 0 && canResume && (o.Resume == nil || *o.Resume) && continuable(found, part.name) {
		size, part.info = found.Size(), found
	}

	cl := &call{method: http.MethodGet, path: p, query: q, accept: csvType, long: true}
	if size > 0 {
		cl.rangeHeader = "bytes=" + strconv.FormatInt(size, 10) + "-"
		cl.passStatus = http.StatusRequestedRangeNotSatisfiable
	}
	ans, err := b.c.send(ctx, cl, true)
	if err != nil {
		return 0, err
	}
	defer ans.stream.Close()
	switch {
	case size > 0 && ans.status == http.StatusPartialContent:
		total, ok := continuesAt(ans.header.Get("Content-Range"), size)
		if !ok {
			return 0, partMismatch(ans) // the body is closed unread, the partial file untouched
		}
		f, err := part.openAppend()
		if err != nil {
			return 0, err
		}
		if n, err = writeBody(f, size, ans.stream); err != nil {
			return 0, err
		}
		if n != total {
			return 0, partMismatch(ans) // the partial file keeps what was written
		}
	case size > 0 && ans.status == http.StatusRequestedRangeNotSatisfiable:
		if ans.header.Get("Content-Range") != "bytes */"+strconv.FormatInt(size, 10) {
			// Longer than the result file, so not a prefix of it.
			if rerr := os.Remove(part.name); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
				return 0, fileError(rerr)
			}
			body, rerr := io.ReadAll(io.LimitReader(ans.stream, 64<<10))
			if rerr != nil {
				return 0, rerr
			}
			return 0, b.c.errorFromResponse(ans.status, ans.header, body)
		}
		n = size // the partial file is already complete
	default:
		// A fresh download, or the whole file answering a resume: written from byte 0, nothing appended.
		f, err := part.create()
		if err != nil {
			return 0, err
		}
		if n, err = writeBody(f, 0, ans.stream); err != nil {
			return 0, err
		}
	}
	if err := part.check(); err != nil {
		return 0, err
	}
	if err := keepMode(part.name, path); err != nil {
		return 0, err
	}
	if err := os.Rename(part.name, path); err != nil {
		return 0, fileError(err)
	}
	return n, nil
}

// partFile is Download's own partial file, <path>.<job id>.<shape>.part. It is never opened through a link: anything
// but a regular file at its name (a symbolic link, a directory, a FIFO) is a file error before any request, and
// nothing a link points to is read, written or created. Only a partial file this user owns with no other name (one
// hard link) is continued; any other file there is replaced, never appended to. A new one is created by this call
// alone (O_CREATE|O_EXCL, which never follows a link) and readable only by its owner (0600), one left by an older
// version is set to 0600 when it is continued, and every later step checks it is still that same file (os.SameFile:
// device and inode). On POSIX the opens also carry O_NOFOLLOW; Windows has no such flag and no POSIX owners or
// permission bits, and there the exclusive create and the same-file and one-name checks give the same result.
type partFile struct {
	name string
	info fs.FileInfo // the file checked before the request or created by this call; nil = none yet
}

// lstatPart is the partial file's own Lstat (a link is never followed), or nil when there is none. Anything but a
// regular file there is a file error: it is never written through or replaced.
func lstatPart(name string) (fs.FileInfo, error) {
	info, err := os.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fileError(err)
	case !info.Mode().IsRegular():
		return nil, fileError(&fs.PathError{Op: "open", Path: name, Err: errNotRegular})
	}
	return info, nil
}

// errPartReplaced: the partial file is no longer the file this call checked or created.
var errPartReplaced = errors.New("the partial file was replaced during the download")

func (p *partFile) replaced() *Error {
	return fileError(&fs.PathError{Op: "open", Path: p.name, Err: errPartReplaced})
}

// openAppend opens the checked partial file to append: never through a link, and only the very file checked before
// the request (same device and inode, one name, the same size). One an older version left readable by others is
// readable by its owner only from now on.
func (p *partFile) openAppend() (*os.File, error) {
	f, err := os.OpenFile(p.name, os.O_WRONLY|os.O_APPEND|oNoFollow, 0)
	if err != nil {
		return nil, fileError(err)
	}
	info, err := f.Stat()
	switch {
	case err != nil:
		err = fileError(err)
	case !info.Mode().IsRegular() || !os.SameFile(info, p.info) || info.Size() != p.info.Size() || !oneName(info, p.name, f):
		err = p.replaced()
	default:
		if cerr := ownerOnly(f); cerr != nil {
			err = fileError(cerr)
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// create makes a new partial file of this call's own, readable by its owner only: whatever sits at its name is
// removed first (a link itself, never what it points to), and the exclusive create fails rather than open a name
// that came back.
func (p *partFile) create() (*os.File, error) {
	if err := os.Remove(p.name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fileError(err)
	}
	f, err := os.OpenFile(p.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600)
	if err != nil {
		return nil, fileError(err)
	}
	if p.info, err = f.Stat(); err != nil {
		_ = f.Close()
		return nil, fileError(err)
	}
	return f, nil
}

// check, before the move: the partial file is still the file this call checked or wrote (never a link).
func (p *partFile) check() error {
	info, err := os.Lstat(p.name)
	switch {
	case err != nil:
		return fileError(err)
	case !info.Mode().IsRegular() || !os.SameFile(info, p.info) || !oneName(info, p.name, nil):
		return p.replaced()
	}
	return nil
}

// destination settles where Download writes before any request: a symbolic link at path is resolved
// fully, so the partial file sits beside the real file and the move replaces the link's target, never the link; a
// link that does not resolve, or a directory, FIFO or device at the destination, is a file error.
func destination(path string) (string, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		resolved, rerr := filepath.EvalSymlinks(path)
		if rerr != nil {
			return "", fileError(rerr)
		}
		path = resolved
	}
	switch info, err := os.Stat(path); {
	case err == nil && info.IsDir():
		return "", fileError(&fs.PathError{Op: "open", Path: path, Err: syscall.EISDIR})
	case err == nil && !info.Mode().IsRegular():
		return "", fileError(&fs.PathError{Op: "open", Path: path, Err: errNotRegular})
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "", fileError(err)
	}
	return path, nil
}

var errNotRegular = errors.New("not a regular file")

// keepMode copies the permission bits of a regular file at path onto the partial file just before the move, so a
// file the caller restricted (e.g. 0600) stays restricted. Windows has no POSIX permissions: skipped there.
func keepMode(part, path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fileError(err)
	case !info.Mode().IsRegular():
		return fileError(&fs.PathError{Op: "rename", Path: path, Err: errNotRegular})
	}
	if err := os.Chmod(part, info.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)); err != nil {
		return fileError(err)
	}
	return nil
}

// shapeKey names the results shape in the partial file's name: <filter>-<columns>-<escaping>, e.g.
// all-original-escaped or valid+catch_all-email_only-raw. The options are already checked.
func shapeKey(o *DownloadOptions) string {
	filter := "all"
	if len(o.RowFilter) > 0 && !(len(o.RowFilter) == 1 && o.RowFilter[0] == ResultsFilterAll) {
		names := make([]string, len(o.RowFilter))
		for i, f := range o.RowFilter {
			names[i] = string(f)
		}
		filter = strings.Join(names, "+")
	}
	columns := string(ColumnsOriginal)
	if o.Columns != "" && o.Columns != ColumnsOriginal {
		columns = string(ColumnsEmailOnly)
	}
	escaping := "escaped"
	if o.EscapeFormulas != nil && !*o.EscapeFormulas {
		escaping = "raw"
	}
	return filter + "-" + columns + "-" + escaping
}

// continuesAt parses a 206 Content-Range "bytes <start>-<last>/<total>" and reports its total when it starts at size.
func continuesAt(contentRange string, size int64) (int64, bool) {
	spec, ok := strings.CutPrefix(contentRange, "bytes ")
	if !ok {
		return 0, false
	}
	span, totalText, ok := strings.Cut(spec, "/")
	if !ok {
		return 0, false
	}
	startText, lastText, ok := strings.Cut(span, "-")
	if !ok {
		return 0, false
	}
	if !asciiDigits(startText) || !asciiDigits(lastText) || !asciiDigits(totalText) {
		return 0, false // ParseInt alone would take a sign ("+5")
	}
	start, err1 := strconv.ParseInt(startText, 10, 64)
	last, err2 := strconv.ParseInt(lastText, 10, 64)
	total, err3 := strconv.ParseInt(totalText, 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || start != size || last < start || total <= last {
		return 0, false
	}
	return total, true
}

func asciiDigits(s string) bool {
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

// partMismatch is the error for an answer that does not continue the partial file.
func partMismatch(ans *answer) *Error {
	return &Error{
		Kind:      KindEmailValidation,
		Status:    ans.status,
		Code:      CodeUnexpectedResponse,
		Message:   msgPartMismatch,
		RequestID: ans.requestID,
	}
}

// fileError is a failure to read, open, write or move a download file: an *Error (KindInvalidRequest, status 0, code
// invalid_request) whose Err is the os error, so errors.Is(err, fs.ErrPermission) and errors.As with *fs.PathError
// still work.
func fileError(err error) *Error {
	return &Error{Kind: KindInvalidRequest, Code: CodeInvalidRequest, Message: msgFileFailed, Err: err}
}

// resumable reports whether the API serves this results shape in parts: every row, or valid, invalid or unknown
// alone with EscapeFormulas false; Columns original. catch_all and disposable share one stored file, so the API
// answers either alone with the whole file, built on the fly.
func resumable(o *DownloadOptions) bool {
	if o.Columns != "" && o.Columns != ColumnsOriginal {
		return false
	}
	switch {
	case o.RowFilter == nil, len(o.RowFilter) == 1 && o.RowFilter[0] == ResultsFilterAll:
		return true
	case len(o.RowFilter) == 1:
		switch Status(o.RowFilter[0]) {
		case StatusValid, StatusInvalid, StatusUnknown:
			return o.EscapeFormulas != nil && !*o.EscapeFormulas
		}
	}
	return false
}

// writeBody writes the body into the open file f, which holds offset bytes, closes it and returns its new size.
func writeBody(f *os.File, offset int64, body io.Reader) (int64, error) {
	n, err := io.Copy(onlyWriter{f}, body)
	if cerr := f.Close(); err == nil && cerr != nil {
		err = cerr
	}
	if err != nil {
		var apiErr *Error
		if errors.As(err, &apiErr) {
			return 0, apiErr // a read failure: the partial file stays for the next call
		}
		return 0, fileError(err)
	}
	return offset + n, nil
}

// onlyWriter hides the file's ReadFrom, so io.Copy reads the body in bounded chunks through its Read.
type onlyWriter struct{ w io.Writer }

func (o onlyWriter) Write(p []byte) (int, error) { return o.w.Write(p) }

// WaitOptions are the optional arguments of Wait.
type WaitOptions struct {
	// Interval between polls (0 = 5 s; at least 1 s).
	Interval time.Duration
	// Timeout gives up after this long with a ConnectionError, Code CodeTimeout (0 = no limit). The context's
	// deadline also ends the wait (Code CodeAborted).
	Timeout time.Duration
	// OnProgress is called with every polled job.
	OnProgress func(job *BulkJob)
}

// Wait polls a job and returns it once it is completed, failed, cancelled or expired, or once it is ready with an
// ErrorCode (it could not start, for example insufficient_credits: buy credits, then call Start). Check job.Status
// before downloading results. A job created with Start false is analyzed first and then waits in ready until you
// call Start: call Start once it is ready (a start while it is still analyzing answers 409), then Wait. Each poll
// follows the normal retry rules.
func (b *BulkService) Wait(ctx context.Context, jobID string, opts *WaitOptions) (*BulkJob, error) {
	if _, err := jobPath(jobID, ""); err != nil {
		return nil, err
	}
	var o WaitOptions
	if opts != nil {
		o = *opts
	}
	interval := o.Interval
	if interval == 0 {
		interval = 5 * time.Second
	}
	interval = max(time.Second, interval)
	var deadline time.Time
	if o.Timeout > 0 {
		deadline = b.c.now().Add(o.Timeout)
	}
	for {
		job, err := b.Get(ctx, jobID)
		if err != nil {
			return nil, err
		}
		if o.OnProgress != nil {
			o.OnProgress(job)
		}
		if job.IsTerminal() || job.isStuckReady() {
			return job, nil
		}
		if !deadline.IsZero() && b.c.now().Add(interval).After(deadline) {
			// the id asked for, and the status only when it is one of ours: the answer could quote the key
			if !slices.Contains(BulkJobStatuses, job.Status) {
				return nil, &Error{Kind: KindConnection, Code: CodeTimeout, Message: "Bulk job " + jobID + " is still in an unknown state."}
			}
			return nil, &Error{
				Kind:    KindConnection,
				Code:    CodeTimeout,
				Message: fmt.Sprintf("Bulk job %s is still %s.", jobID, job.Status),
			}
		}
		if err := b.c.pause(ctx, interval); err != nil {
			return nil, err
		}
	}
}
