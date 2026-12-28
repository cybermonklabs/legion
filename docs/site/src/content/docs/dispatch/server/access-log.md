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

A results GET that sends a fixed-commit comparison also writes `github_comparison_calls`: the sends for that attempt, including any token requests, pages and retries sent through Dispatch's GitHub transport.
These calls also count in `github_calls`.
The request that starts the attempt counts its calls; requests that wait for its answer do not.
A stored answer or a permit refused before any call was sent leaves `github_comparison_calls` out.
Where GitHub answers that comparison 404, the same attempt sends one read of the repository (`GET /repos/{owner}/{repo}`), which tells a commit GitHub does not have from a repository the App cannot see. The line counts that read, with any token request it makes, as `github_repository_probes` and not as `github_comparison_calls`; a line that sent none leaves the field out.
With the continuous integration (CI) record serving, `github_calls` on either results GET is exactly `github_comparison_calls` plus `github_repository_probes`, each zero where its field is absent.

A results read at the present time (`GET /api/v1/issues/{key}/results`, `GET /api/v2/issues/{key}/checks`) writes `log_id`, an id the request makes for the lines of its own work, among the optional fields, once it has read the checks of the issue's Verification document and their results.
A read of an issue with no Verification document, a read that fails before then and a read at a cut (`as_of`) write none.
A result write (`POST /api/v1/issues/{key}/results`, `POST /api/v2/issues/{key}/results`) also uses a `log_id` when it reads and stores the facts its result needs.
A merge bot gate read, which has no request, makes an id of its own where a request's read would write `log_id`.
Where Dispatch reads results through the secrets broker, a request whose work takes a broker token for GitHub writes one too.

Use `log_id` to join the request line to the results cause lines, the result write's bound line and the broker-backed GitHub lines below.

A results read at the present time writes `dispatch: a results read could not learn a fact its answer rests on`, at INFO, for each check whose pass or a result's commit reads `unknown`, whose CI reads `unread`, or a subject of whose pass reads `unknown` for `read_failed` or has its CI `unread`:
one line for each cause the read met reading that check, written once however many checks it serves.
The line's fields are `dependency`, what the read was of (such as `a commit's pull requests` or `a pull request's history`); `issue`, `repo`, `commit`, `branch`, `merge` and `number`, which identify it; `base` and `via`, which distinguish comparison or token routes where recorded; `object_kind`, `object_name`, `object_id` and `attempt`, which identify a CI repair object or workflow attempt; `checks`, the block IDs of the checks the cause served; and `error`.
For a stored unread fact, `earlier_at` and `earlier_error` come from the stored row, with `earlier_log_id` when the writer recorded an ID.
When the database marks a pull request head incomplete because it lacks proof of a whole history read, it records `judged before the whole commit-history read` without an ID.
An incomplete head without a stored stamp supplies none of the three fields.
Concurrent result writes on one server share an in-flight read of the same repository's default branch.
If that read fails, the stored cause names the write that sent the request, not a write that waited for it.
For a fact left unread by the writer's read bound, the cause explains that bound instead of reporting a failed GitHub request.
If no writer recorded the fact, there is no earlier attempt to identify.

`read_id` names the read a line is part of, and only these lines carry it:
Delivery's `dispatch delivery: a pull request head is attributed without its commit messages` and `dispatch delivery: a pull request's history read met a rate limit`, where that read has an id;
Delivery's `dispatch delivery: a read stamps a pull request head it could not complete`, with `repo`, `number` and `cause`, records a writer's incomplete head stamp;
and the merge window reconcile's summary lines, `dispatch: merge window refresh` and `dispatch: merge window reconcile pass`, with their pass's id.
The ID can come from a result write's `log_id`, an intake's GitHub delivery ID, or the ID of a delivery reconcile pass, merge window refresh or merge window reconcile pass.
An `earlier_log_id` can match an earlier line's `log_id`, `read_id` or `delivery_id`.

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


## Results writer bound

When a webhook intake event or result write needs more than 20 GitHub reads to settle its results facts, the writer leaves the remaining facts unread with `read_bound`.
It logs `dispatch: a results writer reached its bound of GitHub reads` at INFO and increments `envoy_dispatch_results_writer_bound_total` once.
The line has `writer` and `unread`, the number of facts it stored unread.
For `writer=result_write`, it also has `issue` and `log_id`.
For `writer=intake`, it has `delivery_id`, `repo` and either `branch` for a push or `number` and `issues` for a merge.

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
