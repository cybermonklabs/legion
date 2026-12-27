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
These are physical requests, including conditional validations answered `304` and empty continuation probes, not primary rate-limit points.

A results read at the present time (`GET /api/v1/issues/{key}/results`, `GET /api/v2/issues/{key}/checks`) writes `log_id`, an id the request makes for the lines of its own work, among the optional fields, once it has read the checks of the issue's Verification document and their results.
A read of an issue with no Verification document, a read that fails before then and a read at a cut (`as_of`) write none.
A result's record (`POST /api/v1/issues/{key}/results`, `POST /api/v2/issues/{key}/results`) writes one where it starts a read-through of its commit's pull requests: where Dispatch reads GitHub for results, the check's issue resolves to a repository, and the read of its stored heads finds no open or merged pull request headed at the commit that is credited to the issue or that the issue links in a repository it does not resolve to.
A merge bot gate read, which has no request, makes an id of its own where a request's read would write `log_id`.
Where Dispatch reads results through the secrets broker, a request whose work takes a broker token for GitHub writes one too.

`log_id` is on the request line, on the lines a results read or a merge bot gate read writes through its own logger, and on the `dispatch: broker-backed GitHub token used` and `dispatch: broker-backed GitHub comparison answered` lines (below), and on no other line.
A result's record writes its own lines through slog's default logger, so none of them carries it, except, where Dispatch reads results through the secrets broker, its broker-backed lines: those of its check that the repository holds the commit, before the write, and those of its read-through.
A results read's own lines include `dispatch: a results read's history read stopped at the results history deadline`, at INFO, which names a history read the read's GitHub deadline stopped: its `dependency`, `issue`, `repo`, `number` and `head`, `calls`, the pages it held a repository token for, each counted once however many tries it took, `pages_left`, its comparison's pages it had not read (`-1` where the comparison's first page had not answered), `github_wait_ms`, the time its calls waited on GitHub, `results_slot_wait_ms`, the time the read waited for its results slot, and `error`.
Delivery's lines of the attributions a results read makes go through the read's logger too, the first three `read_id` lines below among them.

A results read at the present time writes `dispatch: a results read could not learn a fact its answer rests on`, at INFO, for each check whose pass or a result's commit reads `unknown`, whose CI reads `unread`, or a subject of whose pass reads `unknown` for `read_failed` or has its CI `unread`:
one line for each cause the read met reading that check, written once however many checks it serves.
The line's fields are `dependency`, what the read was of (such as `a commit's pull requests` or `a pull request's history`); `issue`, `repo`, `commit`, `branch`, `merge` and `number`, those that name that read; `base` and `via`, where a captured history base or repository-token route distinguishes it; `object_kind`, `object_name`, `object_id` and `attempt`, where a CI repair object or workflow attempt distinguishes it; `checks`, the block ids of the checks the cause served; and `error`.
`earlier_at` and `earlier_error`, with `earlier_log_id` where that read had an id, name the earlier read whose failure the cause rests on, as a failed claim, a hold, a stored row's stamp or another read's fetch that the read joined records it: when it was made, its error and its id.
The stamp the database gives a row it judges incomplete for want of a whole read's marker names no id, so a line resting on it has no `earlier_log_id`, and its `earlier_error` is `judged before the whole commit-history read`.
A row left incomplete before migration `20261226211207` added the stamp holds none until a later write gives it one, and an older build's write, while a release rolls or after a rollback, can leave an incomplete row with none; a line resting on such a row has none of the three fields.

`read_id` names the read a line is part of, and only these lines carry it:
Delivery's `dispatch delivery: a pull request head is attributed without its commit messages` and `dispatch delivery: a pull request's history read met a rate limit`, where that read has an id;
Delivery's `dispatch delivery: a read stamps a pull request head it could not complete`, with the `repo`, the `number` and the `cause`, which a read writes where it stamps a pull request's head row incomplete with its own id for a cause other than its history read; a read-only caller's read stamps only its own answer, so no stored row holds that stamp;
and the merge window reconcile's summary lines, `dispatch: merge window refresh` and `dispatch: merge window reconcile pass`, with their pass's id.
The id is a results read's `log_id`, the id a merge bot gate read makes, a result's record's `log_id`, an intake's GitHub delivery id, or the id of a delivery reconcile pass, which its close step shares, or of a merge window refresh or reconcile pass.
An `earlier_log_id` is one of these ids, so the lines that carry it as `log_id` or `read_id` are that earlier read's.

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


## Handler error lines

A server fault writes an ERROR line beside the request's access-log line: `dispatch: API handler failed`.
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
The server's own logger writes INFO and above (`prepareStartup` in `cmd/dispatch/startup_preflight.go`), so a running server leaves that DEBUG line out.
