---
title: Access log
---
## Access log

Dispatch logs a line like this for a request:

```json
{"time":"2026-10-25T05:55:15.446Z","severity":"INFO","message":"dispatch: request","method":"POST","route":"/api/v1/issues","path":"/api/v1/issues","caller_kind":"session","caller":"session-0123456789abcdef","host":"a.example.test","address":"203.0.113.9","peer":"192.0.2.1","user_agent":"dispatch-cli/1.0","status":201,"elapsed_ms":10,"bytes":412,"db_ms":6,"db_calls":4,"db_wait_ms":0,"roster_wait_ms":0,"horizon_wait_ms":0,"github_calls":0,"commit":"0123456789abcdef0123456789abcdef01234567","credential":"shared-token"}
```

In Cloud Logging, the members are the entry's `jsonPayload`, and `severity` sets the entry's own severity.
Stored logs and rolled-back processes can also hold the same fields as slog text (`msg="dispatch: request" method=POST ...`, Cloud Logging's `textPayload`), so a reader of stored or production lines must accept both forms and read each field by its name.
A saved search for the text form, such as `msg="dispatch: request"` or `elapsed_ms=`, finds no JSON line: search for `jsonPayload.message="dispatch: request"` and the other `jsonPayload` fields.
Match the message whole, because the previous-shared-token warning starts with the same words.

`commit` names the build that served the request, so the lines of two builds that serve at one time can be told apart.
It is empty for a build with no commit stamp.

`horizon_wait_ms` is the time that the request's reads waited for a safe horizon of the event log, added together.
Reads that one request runs side by side each add their own wait, so it can pass `elapsed_ms`.
It leaves out the wait of a live socket, whose first subscription after a start can wait for the horizon too.
It overlaps `db_ms` and `db_wait_ms`, so do not add the three: a request that starts an observation of the horizon counts that observation's statements and its wait for a connection there too, and a request that joins one does not.

To see what made that wait long, read the `dispatch: event horizon lag behind the head` lines of the same process and the same seconds, with `horizon=events`:

- `acquire_max_ms` is the longest wait of an observation for its database connection.

- `observe_max_ms` is the longest time that an observation's statements took.

- `persist_max_ms` is the longest write of the horizon to `event_horizon`, which only the request that started the observation waits for.

- A long `lag_ms` with a `safe_horizon` that does not move shows that the newer events were not proven safe in that time.
  It does not show why, and names no write that held them back.

Each maximum covers the calls that ended since that horizon's previous line, the failed ones too, and is `0` where none ended or each took less than a millisecond.
A line comes before the write that its own observation starts, and other lines can come while that write runs: the first line after the write ends carries it.
The maxima cover every caller of the process, so they do not prove which observation one request waited for.

A request of the web app also has these fields:

- `web_build`: the build of the page, as the path of its entry chunk.

- `web_browser`: an identifier that the browser keeps for Dispatch, so all its tabs have the same one.
  A browser that refuses the page its storage gives each load of the page a new one.

- `web_tab`: an identifier of one loaded page.
  A reload gives a new one.

- `web_read`: what the request was for, which is one of four words.
  `initial` is a first read of something while the page loads.
  `background` is a read that the page starts on its own: after an event, when the window gets the focus or the network comes back, or on a timer.
  `write` is a request that is not a `GET`, and the page's questions about how much of its own upload arrived.
  `interactive` is every other read.

- `started_at`: when Dispatch started to handle the request, in UTC with milliseconds.
  `time` is when the request ended.

The live socket and the sockets of documents give these values, without `web_read`, in their query, because a browser sets no header on a websocket.
A `web_browser` or `web_tab` that is longer than 64 characters, or that has a character other than an ASCII letter, a digit or a hyphen, and a `web_read` that is none of the four words, are not in the line.
Every caller can send any of these values, so they give no access and prove nothing about who sent the request.

To count what one browser read on its own in a minute, count the lines of one `web_browser` with `web_read="background"` by `started_at`.

The line must never hold a token, a cookie, the raw query string, a request body or a response body: most tokens and the session cookie let their holder act as the caller, and a query or a body can quote private text.
An issue list's line names only the query parameters that the lists take (`query_keys`): any other name in a query can be text that its caller wrote, as after an `&` that a search did not encode.

Dashboard pages, the dashboard files of the process's own build, health checks and metrics scrapes write no access line, so that they do not bury the callers; a page or file request refused for its `X-Forwarded-For` does write one.
A request under `/assets/` for a file that the process's own build does not have writes one, under the route `/assets/`, when Dispatch looks for the file among those of other builds, which the database keeps.
A missing line does not prove that a request never arrived: the `403` for a cookie write from another origin or at a former address, the `421` for a wrong host in local sign-in mode, the `503 NOT_READY` of a process that is starting or stopping, and the `307` that Go's request router gives an unclean path or one without its trailing slash come before any route and write none.
The `410 API_V1_ENDED` for a request under `/api/v1` that no route serves writes one under the route `unmatched`, so that its `address` and `user_agent` show what still sends it.
On a line whose `caller_kind` is `session`, the session id is the caller's own text unless `credential` starts with `broker-token:`.
For callers that share one credential, `address` and `user_agent` can tell them apart.
A `499` on a write does not say whether it committed: the client can leave while the commit runs.
The server logs at INFO and above, so the DEBUG line that replaces an error line when the client left never reaches the log.
A handler that panics before it writes a status logs `500` with `"aborted":true`, but net/http closes the connection and sends none.

Each process draws its own random key for `search_key`, so that nobody can hash a guessed query to match it.
So two equal values mean the same search only within one process.

To trace a result read that used a secrets broker token, join its access line by `log_id` to the `dispatch: broker-backed GitHub token used` line and, where GitHub compared the commits, the `dispatch: broker-backed GitHub comparison answered` line.
Join the token line's `grant_id` to `grant` on the broker's `broker: released a grant` line, and that line's `request` to `request_id` on the broker's `broker: grant log` decision line.

### Where a document edit's time went

The line of a `POST` to a document's `edits` route also has these fields:

- `edit_queue_wait_ms`: its wait for its turn among the writes to the document's issue in this process, or to the document where it has no issue, before and after its load and without the load.

- `edit_lock_wait_ms`: the time in which it opened its transaction once it had its turn.
  In it the edit gets a database connection, takes the lock that all writes to the document's issue share, or all writes to the document where it has no issue, and makes its first checks under that lock.
  It is long when another Dispatch process has the lock.
  A try that found the lock busy at once, after which the edit waited for its turn again, is not in it.
  A try that waited for the lock is in it, also when it then found a further lock busy, or when the edit's own time limit ended the wait.
  An edit in an approved command has such a limit.

- `edit_lock_held_ms`: the time from then to the end of its commit or its rollback, with its waits for any further locks.
  The database can release the lock earlier when it aborts the transaction.

- `edit_load_ms`: its loads of the document from the database, whole or only the updates that a copy in memory lacks, with decoding and construction of the copy that the edit changes, including a check or copy of a document already in memory during the load.

- `edit_servers_wait_ms`: its questions to other Dispatch processes about the document, from each send to the answer of the process that owns it or to the end of the wait, including a failed send.
  It asks only when another process owns the document.
  An edit that writes text asks what that process holds of it.
  An edit that replaces the stored history of a document past the decode limit asks whether the document is open there, and can also ask whether that process still runs.

- `edit_document_open`: whether this process had the document open when the edit first read it, including prevalidation.

- `edit_history_bytes`: the size of the document's stored history, read before the edit waits for its turn.
  A write that commits during that wait is not in it.

- `edit_operations`: the number of operations in its batch.

- `edit_document_bytes`: the size of the document as Markdown, with the edit in it.
  An edit that was refused, or that changed nothing, has none.

A missing field is a step that the edit did not need or did not reach, so a `0` is a measured 0.
An edit that ends before its transaction is open, such as one refused because its issue is closed, has no `edit_lock_held_ms`.
`edit_history_bytes` is also missing when its read failed or took longer than 250 ms: the edit goes on without it.
Those 250 ms start with the statement.
The wait for a database connection comes before them, and so does the preparation of the statement on a connection that has not run it yet, so an edit can wait longer than that.
A step that an edit takes more than once shows the sum of its times.
An edit of an open document usually loads nothing.
A true `edit_document_open` beside an `edit_load_ms` means that a later read needed the stored history: the open copy was behind the database, or it closed in between.
An edit with operations or a `precondition` loads a document that is not open before it asks for the lock, so that load is not part of `edit_lock_held_ms`.
A later load and the wait for another process are part of `edit_lock_held_ms` when they happen under the lock, so do not add them to it.
An edit that waits under the lock while another request loads the same document shows that wait in `edit_lock_held_ms` alone.
An edit with no operations and no `precondition` can open the document itself: the restore of the document's guarded part after that load is in `edit_lock_held_ms` alone too.
After its commit, an edit that added text checks that the document kept it, and can load the document again: that time is in `elapsed_ms` alone.

## Access writer

A log pipe that stops reading holds no request on its access line or on a diagnostic written to that pipe.
Both use bounded queues with writer goroutines.
Until the diagnostic queue starts, before the server listens, diagnostics go straight to standard error, and a logger made in that time writes to the queue once it has started.
The serving diagnostic queue and the stop-report queue each hold at most 4,096 writes or 8 MiB of queued data, and one write can hold several lines, as a search coverage report does.
The access queue has the same limits.
Queued data is not the whole buffer allocation: a writer also holds its in-flight line and small buffers for reuse.
Each writer bounds the sum of its line-buffer capacities at 24 MiB, or 72 MiB across the three writers, excluding allocator and queue bookkeeping overhead.
Once drained, each retains at most 8 MiB plus 2 KiB of line-buffer capacity; buffers larger than 2 KiB are not kept for reuse.
A full queue drops new lines, so an access line is no guarantee, and `envoy_dispatch_access_lines_total` counts each access line under `written`, `dropped`, `failed` or `abandoned`.
Diagnostics and stop reports count separately in `envoy_dispatch_diagnostic_lines_total`, under the same four outcomes.
Their queued writes can also be lost at a full queue, a failed write or the exit deadline.
A job that holds a lease writes its diagnostics to the diagnostic queue too, so a held pipe does not delay its pass or the release of its lease.

Shutdown gives application requests and documents their drain budgets before closing the access writer.
It counts lines left at the writer's drain bound as `abandoned` while the same HTTP endpoint can still answer `/metrics`.
That endpoint stays available until the process exits, without waiting for a scraper, but when the server's listener itself has failed, `/metrics` ends with it.
A SIGKILL, an out-of-memory kill or a crash from a panic loses queued lines and counts none.
A stop first switches the default diagnostic logger to a separate, empty stop-report queue and only then ends the server's jobs, so a full request-diagnostic queue does not cost a job its last lines, also before the server opens its routes.
Callers enqueue stop diagnostics; a single reporter goroutine writes them to the pipe.
Exit joins its writes only after access-line accounting, within the exit budget.
The stop-report queue can also overflow or abandon lines at that bound, including reports from document shutdown.
A stop that still runs one second after its exit deadline logs `dispatch: the stop still waits after its exit deadline`: `waits_for` names the step that holds it, `waited` says for how long, and `connections_in_use` counts the connections in use of each pool but the health pool.
Neither the drain nor the possible metrics response waits for those pipe writes.

## Upload alignment

Each whole-document Markdown upload that replaces a document's text writes an INFO line once its transaction commits:

```json
{"time":"2026-12-31T05:55:15.446Z","severity":"INFO","message":"dispatch: an upload orphaned the open anchors of blocks its comparisons' bounds left undecided","artifact":"<artifact-id>","orphans":0}
```

`orphans` counts open anchors left orphaned on blocks whose alignment did not finish within its share of the upload's work budget, or that the comparison by words reached after its own budget had ended.
It includes fallen-back parts and unfinished searches in degraded parts, not anchors whose text the upload deleted elsewhere.
A markless open anchor counts when its stored block id identifies one such live block.
An upload under both bounds logs zero, even when it deletes anchored text.
An upload whose transaction rolls back writes no line, and a document created from Markdown, which holds no anchors yet, writes none.

## Handler error lines

A line with an `error.types` field must never hold the error's message, beyond the fixed words of `error.sentinel` and `error.refusal`, or a Postgres error's detail.
A line about a refusal carries the error's structured fields in its place: `error_types`, `sentinels`, the fields an error of the chain gives of its own, such as a rate limit's status and wait, `pg_code`, `pg_constraint` and `pg_table`, and `site`.
A line about a document that does not parse or read back must not quote it.
That text can be private, and a handler that formats an error with `%v` loses the chain that says which refusal it is.
To find the request of a handler's error line, match its `route`, where it has one, and the time to an access line of the same process; overlapping requests with one route and one status cannot be told apart.
