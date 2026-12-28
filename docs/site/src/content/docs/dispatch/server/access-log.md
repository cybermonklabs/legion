---
title: Access log
---
## Access log

Dispatch writes one INFO access-log line when a covered request ends, with no setting to turn it off:

```
time=2026-10-25T05:55:15.446Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues caller_kind=session caller=session-0123456789abcdef host=a.example.test address=203.0.113.9 peer=192.0.2.1 user_agent=dispatch-cli/1.0 status=201 elapsed_ms=10 bytes=412 db_ms=6 db_calls=4 db_wait_ms=0 roster_wait_ms=0 github_calls=0 credential=shared-token
```

The log covers API, WebSocket, sign-in and GitHub proxy requests, not dashboard page loads or routine probes.
It records the caller and request timing without logging token or cookie values, bodies or raw query strings.
See “Field names in the order write emits them” in [`accesslog.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/accesslog/accesslog.go) for the meaning of each field.
From `packages/envoy`, run `go doc ./internal/dispatch/accesslog` for the full coverage rules.

Dispatch can use short-lived, repository-scoped tokens from the secrets broker to read GitHub for check result comparisons without a GitHub App key.
Architecture reads and the App's background jobs still use the configured App.

For a broker-backed result read, the Dispatch access line, the `dispatch: broker-backed GitHub token used` line, and the `dispatch: broker-backed GitHub comparison answered` line share `log_id`.
Join the token-use line's `grant_id` to `grant` on the broker's `broker: released a grant` line.
That line's `request` matches `request_id` on the broker's `broker: grant log` decision line.
The comparison line names the repository and the compared `base` and `head`, but not the authorization header or the response body.

A member of a read of several records (`GET /api/v1/reference-reads`, `GET /api/v2/reference-reads`) whose single read answers a server fault (`5xx`) writes a line of its own beside that request's line; the doc comment of `accesslog.Member` says which fields it carries and when it writes none.
A member whose single read panics ends the read of several as a panicking handler ends its request: that request's line reads `500`, marked `aborted=true`.

The live-stream relay also writes agent-stop and late-answer diagnostic lines.
[`createAgentInterrupt`, `recordLateAgentStop` and `logAgentStop`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/agent_interrupts.go) define their timing, asynchronous registry lookup and withdrawal fields.

## Answer write deadlines

Every mount uses the same HTTP answer boundary, including mounts without an access-log line.
Answers are whole by default, including JSON, errors, dashboard files, `/healthz` and `/metrics`.
Each whole answer has one 25 s write budget.
That budget starts when the header reaches net/http, not when the request arrives.
A header buffered by compression or conditional-read middleware has not reached that boundary.
The handler declares another answer kind before header commitment:

- A successful file-version download, or an artifact version answered as a file, has a 20 s budget for each write and each flush.
  Each write's budget starts once its bytes are read from their source, so a slow source cuts nothing.
  It has no total duration bound.
  An error, JSON or 304 answer on the same route remains whole.

- Each write and each flush of an event stream's frame (the going-request and going-run streams, and the model-draft streams of a Rewrite and a Define) has its own 10 s budget.
  The stream has no total duration bound, and a pause between its frames cuts nothing.

- The unpaged issue listing (`GET /api/v1/issues` streamed) ends every write at its own bound, counted from the listing's start.
  The bound is 130 s unless `DISPATCH_ISSUE_STREAM_BOUND` sets another.
  The whole-answer budget does not apply to it once it writes; an error it answers before its first write is a whole answer.

- A socket upgrade's `101` has the whole-answer budget until the connection is handed to the socket.
  From there `/ws/live` retains its 10 s per-write bound, and `/ws/doc/{room}` retains ygo's per-write bound.

The last budget a download or an event stream set covers what net/http still sends after its handler returns, the end of a chunked body included.

A write-deadline cut closes the connection.
The existing access-log line records `cut=write_deadline` and `aborted=true`.
Its `status` remains the status the handler sent, never `499` for that cut, even if the failed write cancels the request.
This `cut` identifies a transport failure, not the historical-read selection recorded as `cut=as_of` or `cut=token`.
For a whole answer, `write_ms` measures milliseconds from header commitment to the handler's return.
The line is written after recovery and final flushing, so a failed final flush appears on that same line.
The deadline does not reach the next request on a reused connection.
When a request body has not reached its end when the answer's header reaches net/http, net/http reads and discards the rest as the header goes out, or as the answer ends; that read ends at the answer's own deadline.
Where the API's drain before its answer set its own 60 s read deadline and kept it, that read ends at the drain's deadline instead, and a body whose read failed is not read again before the answer, which says `Connection: close`.
A request whose handler aborts with `http.ErrAbortHandler` or panics after its header, or whose answer fails a write, stops that read and its writes at once, and its connection closes.
A panic recovered to the fixed 500 before its header ends as other answers do: the 500 is an answer with its own deadline.
A cut request still has one access-log line, its own.

## Handler panics

Every mount has recovery for unexpected panics on its request's handler goroutine.
Before the header reaches net/http, recovery discards stale headers, keeping a `Connection: close` the server set, and sends one 500 with this fixed JSON body:

```json
{"code":"INTERNAL","error":"internal server error"}
```

An existing access-log line records `status=500`, `aborted=true` and the fixed body's bytes.
After header commitment or a socket upgrade, recovery closes the connection without sending another status.
The existing line keeps the sent status and records `aborted=true`.

The line reads one outcome of the answer: of the ones that happened, the highest in this list, whatever their order.

1. a panic recovered to the fixed 500: `status=500` and `aborted=true`, even if its 500 is then cut;
2. a write-deadline cut: the sent status, `cut=write_deadline` and `aborted=true`;
3. a panic after header commitment or a socket upgrade: the sent status and `aborted=true`;
4. a client close the handler marked: `499`, with no `aborted`;
5. an abort with `http.ErrAbortHandler` or a failed write: the sent status and `aborted=true`.

So an unexpected panic or a cut outranks a client close, never `499`, while a client close outranks the abort it causes.
The panic's ERROR line and counter below do not depend on the outcome the line reads.

Recovery adds no access-log line to a mount that writes none.

Each unexpected panic writes one ERROR line, `dispatch: a handler panicked`, with the method, route, clipped panic text and stack.
It increments `envoy_dispatch_handler_panics_total` once, with `answer="500"` for a precommit 500 or `answer="aborted"` after commitment or upgrade.
A panic with `http.ErrAbortHandler` retains net/http's connection-abort behavior and writes no panic ERROR line or counter increment.
The process continues serving other requests.
Recovery does not cover a panic on another goroutine.


## Handler error lines

A server fault returned by an API handler writes an ERROR line beside the request's access-log line: `dispatch: API handler failed`.
A `500` the handler named also records its answer's `code`.
An unreadable document writes a WARN line: `dispatch: API document outside Proof schema` for a stored tree outside the schema, `dispatch: API document history cannot load` for unloadable history, or `dispatch: API refused a document too large to store` for an oversized write.
A schema refusal from a tree the server produced is logged at ERROR instead.
A document holding an unknown element writes a separate warning naming those elements; an unknown enum value is named by its block and attribute, not its text.
The caller lookup of `POST /auth/logout`, `POST /api/v2/rum/forward` and `GET /api/github/rest/` writes a WARN line, `dispatch: caller lookup failed`, when it answers a `5xx`, with the route, the answer's `code` and the same structured error fields.
After its caller lookup, `GET /api/github/rest/` reads whether its caller is a restricted member; a failed read answers `500 INTERNAL` and writes an ERROR line, `dispatch: the GitHub proxy could not read whether its caller is a restricted member`, with the same structured error fields.

The handler, caller-lookup and restricted-member lines never contain the error's message, which can quote private document text even after formatting loses the identifying error chain.
[`docs.LoggedFault`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/logged_fault.go) owns the structured error fields: fixed refusal and sentinel classes, SQLSTATE and constraint names without row values, and Go types in outermost-first order.
[`logHandlerError` and `handlerSite`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/handler_errors.go) add the answering function and line, past forwarding helpers, and the registered route pattern rather than the request path.
Use that route and time to find the request's access-log line and its caller, path, status and duration.
Document parsing and read-back refusals also omit document text while keeping the full refusal for the caller: a read-back mismatch logs its block id and difference kind, and a parse refusal logs its class.

Ask-repair interval summaries use the same structured error group, so a document refusal and a pass deadline remain visible together without document text.
Boot tasks use that group for a recognized document refusal; other boot failures retain their existing diagnostic message.
Counts, retry decisions and caller refusals are unchanged.

The GitHub proxy, `GET /api/github/rest/`, answers GitHub's failures itself (`proxyREST` in `internal/dispatch/githubapi/proxy.go`).
Its WARN lines name the GitHub path, and beside it GitHub's status, the limit or the GitHub call's error as text where the failure has one.
When the installation lookup reports no installation for the repository, or a suspended one, the proxy answers `404 GITHUB_APP_NOT_INSTALLED`, whose error says when the installation is suspended, and writes no WARN or ERROR line.
A server with no App key answers `503 GITHUB_TOKEN_UNAVAILABLE` and writes `dispatch: GitHub proxy has no App key`.
A token mint that fails for a reason other than a rate limit answers `502 GITHUB_UPSTREAM` and writes `dispatch: GitHub proxy could not mint an installation token`.
A rate limit met at the installation lookup or the token mint answers `503 GITHUB_RATE_LIMITED` with `Retry-After` and writes `dispatch: GitHub proxy answered a rate limit`, since the proxy looks for no kept answer before it holds a token.
A limit met at GitHub's read of the path answers the same way, unless the process can serve a kept answer of that read.
A read that GitHub answers with a `5xx`, that gets no answer, or that a limit holds is served the process's kept answer where there is one ([processes](/legion/dispatch/server/processes/#github-proxy-memory) says which), with `Age` in whole seconds, and writes `dispatch: GitHub proxy served a kept answer`.
Without a kept answer, a `5xx` answers `502 GITHUB_UPSTREAM` with `GitHub answered <status>`, and a read with no answer, such as a timeout or a dropped connection, answers `502 GITHUB_UPSTREAM` with `GitHub read failed`; both write `dispatch: GitHub proxy read failed`.
A body over the proxy's size limit that is not a `5xx`, or a check-run or workflow-run `200` body that does not decode, also answers `502 GITHUB_UPSTREAM`, with an error that names it, and writes the same line.

A failure that is the request's own cancellation, after its client closed the request, is logged at DEBUG in place of `dispatch: API handler failed`, the caller lookup's line, the restricted-member read's line and the GitHub proxy's lines for a failed token mint or a read with no answer, and the request's access-log line reads `499` (`accesslog.ClosedByClient`).
An HTTP write-deadline cut retains its sent status instead, as described above.
The server's own logger writes INFO and above (`prepareStartup` in `cmd/dispatch/startup_preflight.go`), so a running server leaves that DEBUG line out.
