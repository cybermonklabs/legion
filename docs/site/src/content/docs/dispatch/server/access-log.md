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

A request that sent GitHub any call of a pull request's history read (its commit list's pages, its read of the pull request and its comparison's pages, all of caller kind `commit_history`) also writes `github_history_calls`, the number of those calls among `github_calls`, right after `github_calls`; the line of a request that sent none leaves the field out.
The process's load of a history at GitHub's 10,000-commit cap (`delivery.CommitHistories`) asks GitHub on no request's behalf, so no request line counts its calls; they count under caller kind `commit_history` too.

A results read at the present time (`GET /api/v1/issues/{key}/results`, `GET /api/v2/issues/{key}/checks`) writes `log_id`, an id the request makes for the lines of its own work, among the optional fields, once it has read the checks of the issue's Verification document and their results.
A read of an issue with no Verification document, a read that fails before then and a read at a cut (`as_of`) write none.
A result's record (`POST /api/v1/issues/{key}/results`, `POST /api/v2/issues/{key}/results`) writes one where it reads its commit's pull requests through from GitHub.
A merge bot gate read, which has no request, makes an id of its own where a request's read would write `log_id`.
Where Dispatch reads results through the secrets broker, a request whose work takes a broker token for GitHub writes one too.

`log_id` is on the request line, on the lines a results read writes through its own logger, and on the `dispatch: broker-backed GitHub token used` and `dispatch: broker-backed GitHub comparison answered` lines (`packages/envoy/cmd/dispatch/README.md`), and on no other line.
A result's record writes its own lines through slog's default logger, so none of them carries it, except, where Dispatch reads results through the secrets broker, its broker-backed lines: those of its check that the repository holds the commit, before the write, and those of its read-through.
A results read's own lines include `dispatch: a results read's history read stopped at the results history deadline`, at INFO, which names a history read the read's GitHub deadline stopped: its `dependency`, `issue`, `repo`, `number` and `head`, `calls`, the pages it held a repository token for, each counted once however many tries it took, `pages_left`, its comparison's pages it had not read (`-1` where the comparison's first page had not answered), `github_wait_ms`, the time its calls waited on GitHub, `results_slot_wait_ms`, the time the read waited for its results slot, `error`, and `load_id` where the read was waiting on the process's load of a history at GitHub's cap, which goes on reading it.
Delivery's lines of the attributions a results read makes go through the read's logger too, the first three `read_id` lines below among them.

A results read at the present time writes `dispatch: a results read could not learn a fact its answer rests on`, at INFO, for each check whose pass or a result's commit reads `unknown`, whose CI reads `unread`, or a subject of whose pass reads `unknown` for `read_failed` or has its CI `unread`:
one line for each cause the read met reading that check, written once however many checks it serves.
The line's fields are `dependency`, what the read was of (such as `a commit's pull requests` or `a pull request's history`); `issue`, `repo`, `commit`, `branch`, `merge` and `number`, those that name that read; `checks`, the block ids of the checks the cause served; and `error`.
`earlier_error`, with `earlier_at` where that read named its moment and `earlier_log_id` where it had an id, name the earlier read whose failure the cause rests on, as a failed claim, a hold, a stored row's stamp or another read's fetch that the read joined records it: its error, when it was made and its id.
A cause that rests on the process's load of a history at GitHub's 10,000-commit cap names the load's id as `earlier_log_id`: a load still reading the history, or one that ran out of its deadline or stopped with its server, with no `earlier_at`, and a load's failure the process holds, with `earlier_at` the moment it was held.
A stamp a read writes of such a history that no load finished, or of a read with no results read's deadline, names no moment.
The stamp the database gives a row it judges incomplete for want of a whole read's marker names no id, so a line resting on it has no `earlier_log_id`, and its `earlier_error` is `judged before the whole commit-history read`.
A row left incomplete before migration `20261223050004` added the stamp holds none until a later write gives it one, and an older build's write, while a release rolls or after a rollback, can leave an incomplete row with none; a line resting on such a row has none of the three fields.

`read_id` names the read a line is part of, and only these lines carry it:
Delivery's `dispatch delivery: a pull request head is attributed without its commit messages` and `dispatch delivery: a pull request's history read met a rate limit`, where that read has an id;
Delivery's `dispatch delivery: a read stamps a pull request head it could not complete`, with the `repo`, the `number` and the `cause`, which a read writes where it stamps a pull request's head row incomplete with its own id for a cause other than its history read; a read-only caller's read stamps only its own answer, so no stored row holds that stamp;
and the merge window reconcile's summary lines, `dispatch: merge window refresh` and `dispatch: merge window reconcile pass`, with their pass's id.
The id is a results read's `log_id`, the id a merge bot gate read makes, a result's record's `log_id`, an intake's GitHub delivery id, or the id of a delivery reconcile pass, which its close step shares, or of a merge window refresh or reconcile pass.
An `earlier_log_id` is one of these ids or a load's `load_id`.
The earlier read's own lines carry its id as `log_id` or `read_id`; a load's end line carries its id as `load_id`, and the readers that met that load also carry that id as described below.

Delivery's `dispatch delivery: a load of a history at GitHub's commit cap ended`, at INFO, is the line the process's load of such a history writes as it ends: `load_id`, the id it made for itself, its `repo`, `number` and `head`, `calls`, the pages and queries it asked GitHub for, `outcome` (`whole`, `held`, `ran out`, `stopped` or `replaced`) and `error`.
A read that waited on the load or took its held failure names that id as `earlier_log_id` on its cause lines; one whose history deadline stopped it while it waited names it as `load_id` on its history stop line; and each read that writes delivery's `dispatch delivery: a pull request's history was read` names it there as `load_id`: of results reads, a recorded result's read-through alone writes that line, and Delivery's own readers write it too, the intake's head write, the reconcile's refresh of stale heads and its backfill, and the completion of a merged pull request, where the load's held failure answers them.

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
