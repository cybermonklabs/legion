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
Both fields count the requests Dispatch's GitHub clients sent for the request, whatever GitHub answered, each try of a page among them: a call a client answered from its cache, or one a rate limit held before it was sent, counts on no line, and a lookup a client runs once for all its callers counts on the line of the request that started it, if on any, and on no other.

A results read at the present time (`GET /api/v1/issues/{key}/results`, `GET /api/v2/issues/{key}/checks`) writes `log_id`, an id the request makes for the lines of its own work, among the optional fields.
So does a result's record (`POST /api/v1/issues/{key}/results`, `POST /api/v2/issues/{key}/results`) that reads through to GitHub for the pull requests of its commit, which it does in a deployment with a GitHub App, where the commit is taken to be of a repository and the record's read of the stored heads answers that the commit heads no open or merged pull request attributed to or linked from the check's issue.
A results read of an issue with no Verification document compares nothing and writes no `log_id`, nor does one that fails before it has read the document's checks and their results.
A read at a cut (`as_of`) reads nothing from GitHub and writes no `log_id` and none of the lines below.
The merge bot's gate read, which has no request, makes an id of its own in the request's place.

`log_id` is on the lines of a logger made with it, and on the request line, which adds it itself where its request made one; other lines carry none.
A results read at the present time writes its own lines through such a logger, at any level, so `log_id` finds the read each such line was written for and never another.
Its own lines include `dispatch: a results read answers not known for a read that failed`, at INFO, one line for each failed read behind a check the read counts as not known (next sentence), with the checks it served and the error, which holds `the results read's GitHub deadline passed` where the read's GitHub deadline cut that read.
The read counts a check as not known where its pass, a result's commit or a subject of its pass reads unknown, or its CI reads unread, a check whose pass reads no beside such a subject among them.
Its own lines also include `dispatch: a results read's history read stopped at the results history deadline`, which a history read that deadline stopped writes.
Delivery's attribution lines on that read go through the read's logger too: a head attributed without its commit messages, a history read that met a rate limit, a pull request that names an issue of another repository or whose head is in another repository, and a read's stamp of a pull request head it could not complete (below).
Lines written through slog's default logger carry no `log_id`, such as Delivery's branch and merge lines (`delivery/branch.go`, `delivery/merges.go`), the delivery reconcile's lines and its close step's, the GitHub client's rate-limit lines, and the warning of a failed read of a check's issue's repository.
A result's record writes every line of its read through to GitHub through slog's default logger, so none of them carries `log_id`, and Delivery's two history lines below name the record's `log_id` as `read_id`.

`read_id` is on the lines that add it, and on no others.
Delivery's line of a pull request attributed without its whole history, its line of a history read that met a rate limit, and its line `dispatch delivery: a read stamps a pull request head it could not complete` name the read they are part of as `read_id`, where that read has an id: a request's `log_id` (a results read's or a result's record's), the id a merge-bot gate read makes, an intake's GitHub delivery id, or the id of a delivery reconcile pass, its close step's included, or of a merge window refresh or reconcile pass.
So each of these lines on a results read carries the read's id twice, as `log_id` and as `read_id`.
Of the lines the merge window's reconcile writes itself (`delivery/window_reconcile.go`), only its summary lines (`dispatch: merge window refresh`, `dispatch: merge window reconcile pass`) carry `read_id`, their pass's id.
A writer's write that a failed history read leaves incomplete stores its read's id (one of the ids above) as `attribution_incomplete_by`, beside the read's time and cause, until a later write of the row replaces or clears it, and a writer's stamp of an incomplete row as read stores its own the same way.
A complete write stores none, a write judged from the stored keys of a whole history read after its own history read failed among them, and neither does a write its guard refuses (an event older than the row's, or a write that says a merged row is not merged) or a read-only caller's read.
A write left incomplete for a body the listener cut or for an envelope that names no head repository stores its read's id too; a write that a recheck under the row's lock found overtaken stores none, since its attempt was complete when its read's stamp was taken.
Delivery writes its stamp line, at INFO, with the repository, the number and the cause, wherever a stamp names its read: where the intake's write, once applied, leaves a row incomplete for a cut body or an envelope that names no head repository, and where a refresh of the reconcile, its close step, the merge window or a results read, a read-only caller's included, stamps an incomplete row for a pull request or repository GitHub refused or a name GitHub does not allow.
A stamp of a complete row, a stamp whose read has no id, and an overtaken recheck write no such line.
A not-known line whose failure is an earlier read's, where the claim, the hold or the stored row it believes keeps that read's stamp, also names that read: its id as `earlier_log_id` (one of the ids above, left out where that read named none), its time as `earlier_at` and its error as `earlier_error`.
Migration `20261220230601`'s one-time update stamps no row it left incomplete, and the release before's incomplete write of a row clears the row's stamp where it changes its completeness, event time, head or state, so a line that rests on either names no earlier read.
A row the release before wrote complete and the database then judged incomplete, for want of a whole read's marker, takes a stamp that names no id, only that judgement (`judged before the whole commit-history read`) and its moment.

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
