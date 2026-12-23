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
[`accesslog.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/accesslog/accesslog.go) lists the fields in the order `write` emits them.

Dispatch writes each line synchronously to its standard error as the request ends, so a log pipe that stops reading stalls every request.
A `307` redirect that Go's request router answers itself, for a path that is not clean or that lacks its trailing slash, writes no line, since no route runs.
The priorities production check (`packages/dispatch/e2e/acceptance/priorities-production.sh`) reads `user_agent`, `status`, `elapsed_ms` and `bytes` as adjacent fields, so no field may go between them.
`user_agent` and `address` together tell apart callers that share one credential, such as the shared agent token.
`github_calls` counts each hop of a redirect that a GitHub client follows, since Go's HTTP client sends each hop through the counting transport (`accesslog.GitHubTransport`).

A request whose handler panicked before it wrote a status reads `500` with `aborted=true`, though the client gets no status: net/http closes the connection (HTTP/1) or resets the stream (HTTP/2).
A `499` says the client closed the request before its answer: a page that navigated away, a page or proxy that timed out, or a client that left during a write and so does not know whether it committed.
A client that closed only its own side of the connection still reads the status the handler wrote.
Compare `elapsed_ms` with the web app's request deadline, `REQUEST_DEADLINE_MS` (30 s), to tell a slow request from a caller that gave up.

A member of a read of several records (`GET /api/v1/reference-reads`, `GET /api/v2/reference-reads`) whose single read answers a server fault (`5xx`) writes a line of its own beside that request's line; the doc comment of `accesslog.Member` says which fields it carries and when it writes none.
A member whose single read panics ends the read of several as a panicking handler ends its request: that request's line reads `500`, marked `aborted=true`.

The Stop route (`POST /api/v2/agents/{session_id}/interrupts`) writes an INFO `dispatch: agent stop` line for each stop it sends through the live-stream relay, and an INFO `dispatch: late agent stop answer` line for each late answer it accepts.
[`createAgentInterrupt`, `recordLateAgentStop` and `logAgentStop`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/agent_interrupts.go) define their timing, asynchronous registry lookup and withdrawal fields.


## Handler error lines

A server fault writes an ERROR line beside the request's access-log line: `dispatch: API handler failed`.
A `500` the handler named also records its answer's `code`.
A document the server cannot read writes a WARN line: `dispatch: API document outside Proof schema` for a stored tree outside the schema, or `dispatch: API document history cannot load` for a history that cannot load.
A schema refusal from a tree the server produced is logged at ERROR instead.
A document holding an unknown element writes a separate warning naming those elements; an unknown enum value is named by its block and attribute, not its text.
A write refused as too large to store writes a WARN line too: `dispatch: API refused a document too large to store`.

Handler error lines never contain the error's message, which can quote private document text even after formatting loses the identifying error chain.
[`docs.LoggedFault`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/logged_fault.go) owns the structured error fields: fixed refusal and sentinel classes, SQLSTATE and constraint names without row values, and Go types in outermost-first order.
[`logHandlerError` and `handlerSite`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/handler_errors.go) add the answering function and line, past forwarding helpers, and the registered route pattern rather than the request path.
Use that route and time to find the request's access-log line and its caller, path, status and duration.
Document parsing and read-back refusals also omit document text while keeping the full refusal for the caller: a read-back mismatch logs its block id and difference kind, and a parse refusal logs its class.

Ask-repair interval summaries use the same structured error group, so a document refusal and a pass deadline remain visible together without document text.
A boot task that fails on a document refusal logs it in that group too, and logs any other failure with its full error.
