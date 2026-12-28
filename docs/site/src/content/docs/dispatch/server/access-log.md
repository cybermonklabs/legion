---
title: Access log
---
## Access log

Dispatch creates one INFO access-log record when a covered request ends, with no setting to turn it off.
Its own logger encodes the record as one JSON object on stderr through `logging.NewCloudHandler`:

```json
{"time":"2026-10-25T05:55:15.446Z","severity":"INFO","message":"dispatch: request","method":"POST","route":"/api/v1/issues","path":"/api/v1/issues","caller_kind":"session","caller":"session-0123456789abcdef","host":"a.example.test","address":"203.0.113.9","peer":"192.0.2.1","user_agent":"dispatch-cli/1.0","status":201,"elapsed_ms":10,"bytes":412,"db_ms":6,"db_calls":4,"db_wait_ms":0,"roster_wait_ms":0,"github_calls":0,"credential":"shared-token"}
```

`time` is the request's end in UTC.
`severity` and `message` replace slog's `level` and `msg`; each request field is a separate member.
In Cloud Logging, the members are the entry's `jsonPayload`, and `severity` sets the entry's own severity.
Stored logs and rollback processes can also contain the same fields in slog text form (`msg="dispatch: request" method=POST ...`, Cloud Logging's `textPayload`).
Every reader of stored or production access lines in this repository accepts both forms and reads fields by name, never by position.
Match the message exactly: `"message":"dispatch: request"` on stderr, `jsonPayload.message="dispatch: request"` in Cloud Logging, or `msg="dispatch: request"` in a text line.
The previous-shared-token warning starts with the same words but is not an access line.
A saved Cloud Logging search for the text form, such as `msg="dispatch: request"` or `elapsed_ms=`, finds only lines from before the JSON form: search for `jsonPayload.message="dispatch: request"` and the other `jsonPayload` fields to find the lines written since.

The log covers API, WebSocket, sign-in and GitHub proxy requests, not dashboard page loads or routine probes.
It records the caller and request timing without logging token or cookie values, bodies or raw query strings.
The [fields below](/legion/dispatch/server/access-log/#fields) and the definitions and recording helpers in [`accesslog.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/accesslog/accesslog.go) describe each field.
From `packages/envoy`, run `go doc ./internal/dispatch/accesslog` for the full coverage rules.

Dispatch can use short-lived, repository-scoped tokens from the secrets broker to read GitHub for check result comparisons without a GitHub App key.
Architecture reads and the App's background jobs still use the configured App.

For a broker-backed result read, the Dispatch access line, the `dispatch: broker-backed GitHub token used` line, and the `dispatch: broker-backed GitHub comparison answered` line share `log_id`.
Join the token-use line's `grant_id` to `grant` on the broker's `broker: released a grant` line.
That line's `request` matches `request_id` on the broker's `broker: grant log` decision line.
The comparison line names the repository and the compared `base` and `head`, but not the authorization header or the response body.

A member of a read of several records (`GET /api/v1/reference-reads`, `GET /api/v2/reference-reads`) whose single read answers a server fault (`5xx`) writes a line of its own beside that request's line; the doc comment of `accesslog.Member` says which fields it carries and when it writes none.
Its `route` and `path` name the single read, `status`, `elapsed_ms` and `bytes` measure that member, and `member_of` names the enclosing route.
It repeats the enclosing request's caller, host and addresses, but carries none of `db_ms`, `db_calls`, `db_wait_ms`, `roster_wait_ms` or `github_calls`: the request's own line counts that work.
A member answered below `500`, or a member of a request its client closed, creates no member line.
A member whose single read panics ends the read of several as a panicking handler ends its request: that request's line reads `500`, marked `aborted=true`.

The live-stream relay also writes agent-stop and late-answer diagnostic lines.
[`createAgentInterrupt`, `recordLateAgentStop` and `logAgentStop`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/agent_interrupts.go) define their timing, asynchronous registry lookup and withdrawal fields.

## Fields

`status`, `elapsed_ms`, `bytes`, `db_ms`, `db_calls`, `db_wait_ms`, `roster_wait_ms`, `github_calls`, `plugin_receipt_to_accept_ms`, `artifact_version`, `inbox_dismissed`, `inbox_gated`, `inbox_quoted`, `stream_hold_start_ms`, `stream_hold_ms`, `stream_fetches`, `first_byte_ms` and the four `ci_heads_` counts are JSON numbers.
`aborted`, when present, is the boolean `true`; every other member is a string.
The four database and roster fields and `github_calls` are present on every request's own line, at `0` when it spent nothing there, but not on member lines.

| Field | Meaning |
| --- | --- |
| `method` | The request's HTTP method. |
| `route` | The registered route pattern, such as `/api/v1/issues/{key}`, or `unmatched` for a server path or method no route serves, or `refused` for a forwarded-address refusal before routing. |
| `path` | The escaped request path, without its query string. |
| `caller_kind` | `user`, `session`, `token`, `service`, `broker-token`, `shared-token` or `anonymous`, according to how the caller authenticated. |
| `caller` | The person's lowercase email, the session id, the personal token's owner, the service-account subject, or the broker token's writer. `shared-token` and `anonymous` name nobody. A broker token that proves a session names that session. |
| `host` | The client's `Host`, including its case and port; forwarded headers do not change it. Use it to find callers still using a former address. |
| `address` | The caller address selected by `auth.ForwardedAddress` under `DISPATCH_TRUSTED_PROXY_RANGES`. A refused forwarded header records the connection's own address. |
| `peer` | The connection's own address without its port. |
| `user_agent` | The request's `User-Agent`. |
| `status` | The response status; `500` for a panic before any status, or `499` when the client closed the request and it failed for that reason. A stream cut after its first byte keeps the status it sent, so read `aborted` beside it. A keyed write keeps its independent write's answer. |
| `elapsed_ms` | The request's duration in milliseconds; a websocket's whole connection lifetime. |
| `bytes` | Response body bytes written by the handler; a websocket upgrade has status `101` and `0` bytes. |
| `db_ms` | Time in database statements on the request's context, from send until completion, including row scanning. Parallel statements add their own times, so this can exceed `elapsed_ms`. |
| `db_calls` | Statements sent on that context, including transaction statements, each batch statement and each copy; preparing a statement adds no separate call. |
| `db_wait_ms` | Time acquiring pooled connections, including opening a connection; separate from `db_ms`. |
| `roster_wait_ms` | Time reading the listener's shared session-list copy and waiting for a refresh. The stored-copy read also counts in `db_ms` and `db_calls`. |
| `github_calls` | GitHub requests sent on the request's context, including redirects and `304` answers, but not cached answers, calls held before sending or redirects to non-GitHub storage. Detached background work counts on no request line. |
| `read_shape` | The parsed form of a read, never raw query text. It is a JSON string, for example `"read_shape":"exclude=artifacts"`. |
| `credential` | The credential behind a named session: `token:<owner>`, `service:<subject>`, `shared-token` or `broker-token:<writer>`. A broker token can prove the session; the other credentials take the session name from the caller. |
| `member_of` | The enclosing `/api/v1/reference-reads` or `/api/v2/reference-reads` route, on a member line only. |
| `message_id`, `envoy_envelope_id` | Server-assigned correlation ids for a direct send or an accepted delivery. |
| `envoy_stored_at`, `plugin_receipt_to_accept_ms` | Envoy's stored timestamp and the validated time from plugin receipt to acceptance, on an accepted delivery. |
| `search_key` | A process-keyed hash of the normalized search, so repeats can be counted without recording search text. |
| `search_shape`, `search_fallback` | The selected search statement and, when present, its keyword fallback; the primary shape remains when the fallback answers. |
| `cut` | `as_of` for a request served at its query's cut, or `token` for a read-only token's cut; never the cut's timestamp. |
| `web_build` | The dashboard build from `Dispatch-Web-Build`, or the live socket's `web_build` query parameter when no header supplies it. It grants no permission. |
| `query_keys` | On an issue list's `GET`, the names of the list parameters its query uses, sorted and joined with `,`. A name no list takes is left out, since it can be text its caller wrote, and no value is recorded. |
| `advances_form` | The form of an issue list's `advances` filter: `one` for one priority, `keyword` for `none` or `any`, or `several`. It never names the priority. |
| `stream_hold_start_ms`, `stream_hold_ms` | On a streamed answer that took a pooled connection, when it took it after the request's start, and how long it held it. |
| `stream_fetches` | The blocks a streamed answer fetched. |
| `first_byte_ms` | When a streamed answer's first bytes were flushed after the request's start, on one that read a row after that. |
| `stream_end` | Why a streamed answer ended early: `database`, `timeout` or `write`. |
| `request_id` | Correlation id on an eligible browser-timed request that completed without panic or client cancellation. |
| `log_id` | Correlation id shared with the broker-backed GitHub diagnostic lines described above. |
| `upload_source`, `artifact_id`, `artifact_version` | `file-picker` and the committed artifact and version on a signed-in person's successful upload. A replay with retained metadata names the original version. |
| `dispatch_message_id`, `message_source` | The stored message id on a signed-in person's successful direct send, and `live-view` when the request identifies that source. A keyed replay keeps the stored id. |
| `inbox_dismissed` | Threads dismissed by a signed-in person's successful request whose handler records the count; a restore records `0`, and a keyed replay records none. |
| `inbox_state`, `inbox_page` | Parsed state (`unread`, `inbox` or `dismissed`) and page (`first` or `next`) of a signed-in person's successful replies read. |
| `inbox_gated`, `inbox_quoted` | Counts of answered Inbox rows with approval gates or anchored document quotes, including `0`. |
| `ci_heads_whole`, `ci_heads_not_whole`, `ci_heads_unknown`, `ci_heads_failed` | CI-record head reads with no gap, with a gap, with no stored row, or whose read failed. Repeated reads add their counts. |
| `aborted` | The answer's body was cut short: the handler panicked, or the last flush of its answer failed. The access record is still created, and the panic reaches the server. A request its client closed reads `499` and carries no `aborted`. |
| `request_started_at` | With test hooks enabled, the UTC wall-clock time at entry to the root handler, independent of the clock used for `elapsed_ms`. |

`read_shape` joins parsed `name=value` members with `;` in name order.
Enum lists are sorted and joined with `,`, nondefault flags are `true`, filter values are replaced by `set`, list page sizes include their default, and a cut is `as_of=set`.
Default members are omitted except for page size, and a read with none left has no `read_shape`.
For example, the issue read with `exclude=artifacts;include=children` is distinct from the boot read with `exclude=artifacts` alone.
The route's [`readShape` implementation](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/read_shape.go) owns its exact members.

Caller-written `method`, `path`, session `caller`, `host`, `address`, `user_agent` and `web_build` are clipped to 256 bytes without retaining a partial UTF-8 character.
`inbox_state` and `inbox_page` are words the route selected, not raw query text.
A websocket's credential checks while it is open do not change its access line's caller: it remains the caller admitted at the upgrade.

## Access writer

The server encodes the access line on the request's goroutine, then `accesslog.Lines` queues it for a separate writer goroutine.
A blocked stderr does not hold a request on its access line; this guarantee does not cover other log records.
The queue holds at most 4,096 lines and 8 MiB, apart from the one line in an output write.
The writer attempts each queued line with one stderr write, rather than writing its fields separately.

`envoy_dispatch_access_lines_total{outcome}` on `/metrics` counts each offered access line once:

| Outcome | Meaning |
| --- | --- |
| `written` | The output write returned without an error. |
| `dropped` | The queue had no room within either bound, or had already closed. |
| `failed` | The output write returned an error. |
| `abandoned` | The line was still queued, or in a write that had not returned, when the shutdown drain bound expired. |

All four outcomes are served from the first scrape, at `0` until their first line, so a rise between scrapes counts the first loss too.
Member lines use the same writer and counter as requests' own lines.
Requests continue when the queue is full; an access record is not a guarantee that a line reaches stderr.

In its last step, shutdown closes the writer to new lines and gives queued lines up to 5 s to drain, or until the exit deadline if earlier.
That deadline is 25 s after shutdown starts.
At the bound the writer counts the remaining lines, returns without waiting for stderr, and hands a WARN record naming the count to a separate goroutine.
Other stderr records, `dispatch: shutting down` among them, are still written synchronously.
A stopped stderr can therefore block shutdown before it reaches the access writer's close, until Kubernetes ends the pod at its grace period.
Queued access lines can be lost at that kill; SIGKILL and the out-of-memory killer also lose queued lines.
A process that installs no access writer, such as a subcommand or a test, writes the same JSON synchronously in the request's own call.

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
