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

A results read at the present time (`GET /api/v1/issues/{key}/results`, `GET /api/v2/issues/{key}/checks`) writes `log_id` among the optional fields once it has read the checks of the issue's Verification document and their results.
A read of an issue with no Verification document, a read that fails before then and a read at a cut (`as_of`) write none.
A merge bot gate read, which has no HTTP request, makes an id of its own where a request's read would write `log_id`.

A results read at the present time writes `dispatch: a results read could not learn a fact its answer rests on`, at INFO, for each check whose `pass_stands` or a result's `commit_stands` reads `unknown`, whose `ci` reads `unread`, or a subject of whose `pass_stands` reads `unknown` for `read_failed` or has its `ci` `unread`:
one line for each distinct cause the read met reading that check, written once however many checks it serves.
The line's fields are `log_id`, the read's own; `dependency`, what the read was of (such as `a commit's pull requests`, `a pull request's history`, `a head's check runs`, `the listener's CI record of a head`, `Dispatch's CI record of a head` or `a merged pull request`); `issue`, `repo`, `commit`, `branch`, `merge` and `number`, those that name that read; `object_kind`, `object_name`, `object_id` and `attempt`, where a failed CI object or workflow attempt distinguishes it; `checks`, the block ids of the checks the cause served; and `error`.
`earlier_at` and `earlier_error`, the error that failed that read or none where no error did, with `earlier_log_id` where that read had an id, name the earlier read in the same process whose failure the cause rests on: a joined fetch's leader, an in-memory failed commit-pulls claim or a cached failed or unseen repository read.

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
