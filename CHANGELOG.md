# Changelog

All notable changes to the Go SDK. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the
SDK uses [Semantic Versioning](https://semver.org/): a new vocabulary value, option or operation is a minor release;
a removed or renamed public symbol is a major one. The SDK targets API v1 (`/v1/…`).

## [1.3.2] - 2026-12-31

### Fixed

- A successful answer (`2xx`) whose body is not a JSON object, such as `null`, now ends in the error for
  unexpected answers (`unexpected_response`). Before, `null` came back as an empty result.

## [1.3.1] - 2026-12-31

### Security

- Security fixes. Please update to 1.3.1.

## [1.3.0] - 2026-12-30

### Added

- The reason `unspecified` (`ReasonUnspecified`): an `invalid` address whose exact cause is not known. Its action is
  `remove`, as for every other `invalid`.

### Changed

- The bulk example of the README and of the package page creates the job and starts it in two steps, so you see the number
  of addresses before anything is charged.

## [1.2.0] - 2026-12-26

### Added

- `Bulk.Create` sends an `Idempotency-Key`, the same on every attempt of one call, so a list sent again after a lost
  answer makes one job and is charged once. It is now retried after a network failure or a timeout, and after a `409`
  with `Retry-After` (the first upload is still being stored). `BulkCreateParams.IdempotencyKey` sets your own key, for
  a program that may run twice.

### Fixed

- Security fixes. Please update to 1.2.0.
- `Validate`, `Bulk.Start` and `Bulk.Cancel` are sent again after a `429` or `503` only when the answer is the API's
  own. The error page of a proxy or gateway in between does not say whether the API got the request, and a check sent
  twice is charged twice: the call now ends with the error. Reads, and `Bulk.Create` with its key, are sent again as
  before.
- Results are taken only from an answer that says `text/csv`. When something in between answers with a web page (a
  company proxy, the sign-in page of a hotel network), the call ends with an error that names the status and the type.
  Before, that page was handed over as the results, and a download replaced an older file with it. If you put an HTTP
  client of your own into the SDK, it has to pass the answer's `Content-Type` on: without it, results are refused.

## [1.1.1] - not released separately (included in 1.2.0)

Bug fixes, and one stricter check: the base URL must be `https://` (plain `http://` only to `localhost`, `127.0.0.1` or
`[::1]`) and must name a host, so a mistyped one fails when the client is created.

### Changed

- `WithBaseURL` must be an `https://` URL; plain `http://` is accepted only for `localhost`, `127.0.0.1` and `[::1]`
  (local testing). Any other `http://` base URL is now refused when the client is created.
- A client built without `WithHTTPClient` and `WithTransport` now has its own `http.Transport` (a copy of
  `http.DefaultTransport`'s settings, with its own connections) instead of sending through `http.DefaultTransport`.
  `Close()` no longer drops the idle connections of other code in the process. Three things follow:
  - Whatever the program put in place of `http.DefaultTransport` is no longer in the SDK's path: a tracing or retrying
    wrapper, and also a test double. A test that replaced `http.DefaultTransport` to catch the SDK's requests now
    reaches the real API: give the client a transport instead (`WithTransport`, or `WithHTTPClient` with your double).
  - The settings are copied when `New` runs. A proxy or TLS setting put on `http.DefaultTransport` later is not used.
  - Each client keeps its own idle connections until `Close()`. Create one client, share it, and close it at the end.

  `WithHTTPClient(&http.Client{})` sends through `http.DefaultTransport` as before.
- Docs: a `Bulk.Create` that ends in a `timeout` or `connection_error`, or is cancelled (code `aborted`: its context was
  cancelled or its deadline passed), may still have created the job (and, unless `start` was off, charged it). The
  README says to look for it under **Bulk lists** in the dashboard before uploading the list again. A webhook reaches
  only the job's own `WebhookEndpointID` endpoint, and only when the job ends.
- The `Err` of a connection error now describes the network error in words. `errors.As` to `*url.Error` or
  `*net.OpError` and `errors.Is(err, syscall.ECONNREFUSED)` no longer match: use the error's `Code`. `errors.Is` with a
  context error still works.
- A list of addresses may take up to 32 seconds longer than `timeout`.
- `Bulk.Download` writes a `.part` file beside the path and moves it onto the path when complete. A second call
  downloads again.

### Fixed

- Reliability fixes for list runs. Please update.
- Fixes for list downloads. Please update to 1.2.0.
- A `WithBaseURL` that names no host is now refused with an error wrapping `ErrInvalidArgument` from `New` when the
  client is created, instead of creating a client whose every call fails. That covers `https:///v1` (`v1` is a path, not
  a host; `https://` and `https:///` were already refused). It also covers an authority with only a user info, a port or
  empty brackets (`https://user@/v1`, `https://:8443`, `https://[]`), `https://[::]`, a host of only dots, a bad percent
  escape, and a percent-encoded dot or space. A host with an ASCII space or control character is refused the same way,
  so a base URL read from an env file with a trailing newline now fails at construction.
- `Bulk.Create` with a `File` whose reader fails now returns an `*Error` (`KindInvalidRequest`, status 0, code
  `invalid_request`) whose `Err` is the reader's error, so `errors.Is` and `errors.As` still reach it. It was a plain
  error, although every call is documented to return an `*Error`. Nothing is sent.

### Security

- Security fixes. Please update to 1.2.0.

## [1.1.0] - 2026-11-06

Hardening: one behaviour for retries, timeouts, errors, bulk transfers and webhooks across the official SDKs.

### Added

- `WithRequestTimeout(ctx, d)`: a timeout for the calls made with that context, replacing `WithTimeout`; its
  expiry is a `ConnectionError` with code `timeout` (a plain context deadline stays `aborted`).
- `Bulk.Download(ctx, jobID, path, *DownloadOptions)`: streams the result CSV into a file and resumes a partial
  file with `Range: bytes=<size>-` (a `416` with `Content-Range: bytes */<size>` means already complete).
- `HeadersFromMap(map[string]string)` for `VerifyWebhook`.
- `ResultsOptions.RowFilter` (and `DownloadOptions.RowFilter`), a `[]ResultsFilter`, with `ResultsFilterAll` and
  `FilterStatuses(...)`: an empty list, `all` inside a list, and any name that is not one of the five statuses
  (status names retired before 1.0 included) are refused before sending. The 1.0.0 `ResultsOptions.Filter []Status`
  and `FilterAll` (a `Status`) are unchanged and behave as before (an empty list means every row); setting `Filter`
  and `RowFilter` together is refused.

### Fixed

- Transfers (`Bulk.Create` with a `File`, `Bulk.Results`, `Bulk.ResultsStream`) use the timeout as an idle timeout:
  a slow but progressing upload or download is no longer cut after 30 s, and a results stream no longer fails 30 s
  after the request started while the caller reads it. Each stream read waits at most the timeout, and read errors
  are `*Error` (`timeout`, `connection_error` or `aborted`), never a raw `context.DeadlineExceeded`.
- Uploads allow for the kernel's send buffer: while the file is sent, and while its answer is awaited after the last
  byte, the idle bound is `timeout + min(size, 4 MiB) ÷ 128 KiB/s`, so an upload whose buffered tail drains slowly
  is no longer cut after the server has the whole file.
- The SDK bounds every attempt itself, so a transport or response body that ignores the context cannot hang a call.
- `VerifyWebhook` verifies signatures joined with `, ` and refuses a body that is not a JSON object.
- A dead-socket test proves a `POST` or `DELETE` is sent once when the connection dies after the request was read.

## [1.0.0] - 2026-11-04

First version, at parity with the JavaScript and Python SDKs.

- `New(apiKey, ...Option)` with `WithBaseURL`, `WithTimeout` (per attempt, default 30 s), `WithMaxRetries`
  (default 2), `WithMaxRetryWait` (default 10 s), `WithHTTPClient` and `WithTransport`.
- `Validate`, `Credits`, `Usage`, `Status`, and `Bulk.Create`, `Get`, `Start`, `Cancel`, `Results`,
  `ResultsStream` and `Wait`; every method takes a `context.Context`.
- Typed models with pointer fields for nullable values; unknown fields and new enum values decode without error.
- One error type, `*Error`, with `Kind`, `Status`, `Code`, `Message`, `RequestID`, `RetryAfter` and per-kind
  sentinels for `errors.Is`; `ErrInvalidArgument` for argument mistakes.
- Retries for 429/503 (all methods, honouring `Retry-After`) and for failed `GET` requests, with jittered
  exponential backoff; redirects are never followed.
- `VerifyWebhook` and `SignWebhook` (Standard Webhooks, HMAC-SHA256, constant-time comparison).
- Vocabulary constants and lists, `IsStatus`, `IsReason`, `SandboxAddress`.
- Standard library only; Go 1.22 or later.
