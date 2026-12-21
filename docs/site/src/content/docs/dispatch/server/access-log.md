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

A request that sent GitHub any call of a pull request's history read (its commit list's pages, its read of the pull request and its comparison's pages, all of caller kind `commit_history`) also writes `github_history_calls`, the number of those calls among `github_calls`, right after `github_calls`.
The line of a request that sent none leaves the field out.
A results read at the present time (`GET /api/v1/issues/{key}/results`, `GET /api/v2/issues/{key}/checks`) writes `log_id`, an id the request makes for the lines of its own work, among the optional fields.
So does a result's record (`POST /api/v1/issues/{key}/results`, `POST /api/v2/issues/{key}/results`) that reads GitHub for the pull requests of its commit; Delivery's lines of that read name it as `read_id` (below).
A results read of an issue with no Verification document compares nothing and writes no `log_id`, nor does one that fails before it has read the document's checks and their results.
Every line a results read writes through its own logger carries the same `log_id`, at any level, the lines Delivery writes of the reads it makes for that request included, so `log_id` finds the request a line was written for and never another's.
Among them are `dispatch: a results read answers not known for a read that failed`, at INFO, one for each failed read the request's not-known answers rest on, with the checks it served and the error, which holds `the results read's GitHub deadline passed` where the read's GitHub deadline cut that read; `dispatch: a results read's history read stopped at the results history deadline`, which a history read that deadline stopped writes; and the lines Delivery writes on that request of a pull request attributed without its whole history.
Delivery's line of a pull request attributed without its whole history also names the read it is part of as `read_id`: a request's `log_id`, an intake's delivery id or a reconcile pass's id, which the pull request's stored row keeps while it stays incomplete.
A not-known line whose failure is an earlier read's also names that read: its id as `earlier_log_id` (another request's `log_id`, an intake's delivery id or a reconcile pass's id, left out where that read named none), its time as `earlier_at` and its error as `earlier_error`.

A member of a read of several records (`GET /api/v1/reference-reads`, `GET /api/v2/reference-reads`) whose single read answers a server fault (`5xx`) writes a line of its own beside that request's line; the doc comment of `accesslog.Member` says which fields it carries and when it writes none.
A member whose single read panics ends the read of several as a panicking handler ends its request: that request's line reads `500`, marked `aborted=true`.

The live-stream relay also writes agent-stop and late-answer diagnostic lines.
[`createAgentInterrupt`, `recordLateAgentStop` and `logAgentStop`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/agent_interrupts.go) define their timing, asynchronous registry lookup and withdrawal fields.


## Handler error lines

A server fault writes an ERROR line beside the request's access-log line: `dispatch: API handler failed`.
A `500` the handler named also records its answer's `code`.
An unreadable document writes a WARN line: `dispatch: API document outside Proof schema` for a stored tree outside the schema, `dispatch: API document history cannot load` for unloadable history, or `dispatch: API refused a document too large to store` for an oversized write.
A schema refusal from a tree the server produced is logged at ERROR instead.
A document holding an unknown element writes a separate warning naming those elements; an unknown enum value is named by its block and attribute, not its text.

Handler error lines never contain the error's message, which can quote private document text even after formatting loses the identifying error chain.
[`docs.LoggedFault`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/logged_fault.go) owns the structured error fields: fixed refusal and sentinel classes, SQLSTATE and constraint names without row values, and Go types in outermost-first order.
[`logHandlerError` and `handlerSite`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/handler_errors.go) add the answering function and line, past forwarding helpers, and the registered route pattern rather than the request path.
Use that route and time to find the request's access-log line and its caller, path, status and duration.
Document parsing and read-back refusals also omit document text while keeping the full refusal for the caller: a read-back mismatch logs its block id and difference kind, and a parse refusal logs its class.

Ask-repair interval summaries use the same structured error group, so a document refusal and a pass deadline remain visible together without document text.
Boot tasks use that group for a recognized document refusal; other boot failures retain their existing diagnostic message.
Counts, retry decisions and caller refusals are unchanged.
