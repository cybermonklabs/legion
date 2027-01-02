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

To see what made that wait long, read the `dispatch: event horizon lag behind the head` lines of the same process and the same seconds, with `horizon=events` (the lines with `horizon=live` are those of open pages):

- `acquire_max_ms` is the longest wait of an observation for its database connection.

- `observe_max_ms` is the longest time that an observation's statements took.

- `persist_max_ms` is the longest write of the horizon to `event_horizon`, which only the request that started the observation waits for.

- A long `lag_ms` with a `safe_horizon` that does not move shows that the newer events were not proven safe in that time.
  It does not show why, and names no write that held them back.

Each maximum covers the calls that ended since that horizon's previous line, the failed ones too, and is `0` where none ended or each took less than a millisecond.
A line comes before the write that its own observation starts, and other lines can come while that write runs: the first line after the write ends carries it.
The maxima cover every caller of the process, so they do not prove which observation one request waited for.

Three fields show the longest time that the request waited for one database connection:

- `db_first_wait_ms`: before it had its first connection of its own, or until it was refused one.

- `db_later_wait_ms`: after its first connection of its own.

- `db_wait_after_commit_ms`: after it had committed.

[A limit](/legion/dispatch/server/database-limits/#how-long-a-request-waits-for-a-connection) ends each wait that the first two fields count, so a value near its limit shows a pool that is almost full.
They leave out a wait that has no limit.
No limit ends a wait after a commit, so a high value there shows a full pool where no request is refused.
A line without one of the fields had no such wait of a millisecond or more.

A request that waits for a read which another request began counts that read's wait in the first two fields, but not in `db_wait_ms`.
So `db_first_wait_ms` can be larger than `db_wait_ms`.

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
Pictures and files that the browser itself loads, the requests of the service worker, and the posts that the browser monitoring SDK sends to `/api/v2/rum/forward` carry none of these fields.
`web_browser` stands in the same line as the name of the signed-in person, so it is a pseudonym and does not make the line anonymous.

To count what one browser read on its own in a minute, count the lines of one `web_browser` with `web_read="background"` by `started_at`.
The tabs of one browser together start at most 120 of these reads in any 60 seconds.
Tabs of an older build, and tabs of a browser that refuses the page IndexedDB, do not share that limit.

The line must never hold a token, a cookie, the raw query string, a request body or a response body: most tokens and the session cookie let their holder act as the caller, and a query or a body can quote private text.
An issue list's line names only the query parameters that the lists take (`query_keys`): any other name in a query can be text that its caller wrote, as after an `&` that a search did not encode.

`path` keeps the words of the route, issue and project keys, session ids, UUIDs and numbers.
In the place of every other value it holds the route's placeholder, as in `/api/v1/issues/ACME-1/artifacts/{slug}`: that value can be a name that a person or an agent gave, and a document's slug is made from its title.
Where no route served the request, only the words of the routes, keys, UUIDs and numbers stand, and `{name}` is in the place of each other part, a session id that is no UUID among them.
To find one document's requests, search for its id, which the `/api/v2/artifacts/{id}` routes hold.

The same holds for Dispatch's other lines: a page in a CSP report, the path in the previous-shared-token warning, and each topic, document address and error hold `{name}` or `{slug}` in the place of a document's name.
The handler of each of Dispatch's loggers but the access line's, which forms its path itself, puts the slug's placeholder there (`internal/dispatch/text/logform`), so a new line needs no call of its own.
It knows a slug only by the address or the topic around it: name a document by its id, and log no title, file name or bare slug.

The line of `GET /api/v1/reference-reads` and of `GET /api/v2/reference-reads`, which each take other reads in one request, names the routes of those reads in `member_routes`.
It counts only the reads of the page that `limit` and `offset` choose, since the request does not run the others.
It names each route once, in the form of `route`, with the number of its reads: `/api/v1/comments/{id}=2,/api/v2/comments/{id}=1,unmatched=1`.
`unmatched` counts the reads that the request took no route for, and the line never holds their text.
A read inside such a request has a line of its own, with `member_of`, only when it answers `500` or more.
Each of these reads is a `GET`, so to count the calls of a `GET` route, add its lines with the method `GET` or `HEAD` and without `member_of` to its counts in `member_routes`.

Dashboard pages, the dashboard files of the process's own build, health checks and metrics scrapes write no access line, so that they do not bury the callers; a page or file request refused for its `X-Forwarded-For` does write one.
A request under `/assets/` for a file that the process's own build does not have writes one, under the route `/assets/`, when Dispatch looks for the file among those of other builds, which the database keeps.
Its `path` keeps the file's name, which a build gave it, and holds `{path}` in the place of anything else.
A read of a script's source map writes one under the route `/assets/{chunk}.js.map`, and names its caller as the line of an API route does.
The `path` of that line is `/assets/{chunk}.js.map`, without the script's name.
A missing line does not prove that a request never arrived: the `403` for a cookie write from another origin or at a former address, the `421` for a wrong host in local sign-in mode, the `503 NOT_READY` of a process that is starting or stopping, and the `307` that Go's request router gives an unclean path or one without its trailing slash come before any route and write none.
The `410 API_V1_ENDED` for a request under `/api/v1` that no route serves, and the `410 API_ROUTE_ENDED` for a route that `/api/v2` has no longer, write one under the route `unmatched`, so that its `address` and `user_agent` show what still sends it.
On a line whose `caller_kind` is `session`, the session id is the caller's own text unless `credential` starts with `broker-token:`.
For callers that share one credential, `address` and `user_agent` can tell them apart.
A `499` on a write does not say whether it committed: the client can leave while the commit runs.
The server logs at INFO and above, so the DEBUG line that replaces an error line when the client left never reaches the log.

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
  An edit that changed nothing or was refused has none.
  An edit that fails after it changed the document, at its version or at its commit, keeps the size.
  If a block schema is installed after the size is taken and before the version is stored, the version can differ in size by a default of that schema.

- `edit_again_under_lock`: why the edit loaded or copied its document again under the lock, or rendered the whole of it there.
  An edit does this work before the lock, so almost no edit has this field, and each one that has it held the lock for longer.
  Its value is the first of these cases that the edit's last run met:

  - `waiting_update`: this process has the document open, and the document held an update that waits for a missing one when the edit came, or took one in between the edit's copy of it and the lock.

  - `new_schema`: a new block schema was installed between the edit's load and its commit.

  - `replaced_history`: a rebuild replaced the document's history between the edit's load and its lock.

  - `compacted_history`: a compaction took in an update that was stored after the edit's load.

  - `unstored_text`: the edit had copied text that the database then refused or lost, or a repair by the server that was not stored yet.

  - `unfit_update`: an update that was stored after the edit's load waits for a missing one, or takes the document past the number of items that an edit can hold.

- `edit_loaded_twice`: `true` where the edit loaded its document two times or more under the lock.
  This happens where a second case or a second install follows the first, and after `replaced_history` or `compacted_history` where the new history itself holds an update that waits for a missing one, or too many items.

- `edit_runs`: how many times the edit ran, where PostgreSQL ended its transaction for another write and the edit ran again.
  `edit_document_bytes`, `edit_again_under_lock` and `edit_loaded_twice` are then those of the last run, and each time is the sum over all runs.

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

After a full queue dropped writes, the next line that its writer starts is the WARN `dispatch: a full queue dropped log writes`.
Its `dropped` is the number of writes that the full queue dropped since the last such WARN, at every level.
Its `queue` is `access`, `diagnostic` or `stop-report`.
The WARN is one JSON object, as each line of the log is.
Each queue writes one queued line between two such WARNs.
If standard error refuses a WARN, the next one includes its number.
The two counters do not count the WARN itself.
They count a write that comes after its queue closed as `dropped`, and no WARN includes it.

A job that holds a lease writes its diagnostics to the diagnostic queue too, so a held pipe does not delay its pass or the release of its lease.

Shutdown gives application requests and documents their drain budgets before closing the access writer.
It counts lines left at the writer's drain bound as `abandoned` while the same HTTP endpoint can still answer `/metrics`.
That endpoint stays available until the process exits, without waiting for a scraper, but when the server's listener itself has failed, `/metrics` ends with it.
A SIGKILL, an out-of-memory kill or a crash from a panic loses queued lines and counts none.
A stop first switches the default diagnostic logger to a separate, empty stop-report queue and only then ends the server's jobs, so a full request-diagnostic queue does not cost a job its last lines, also before the server opens its routes.
Callers enqueue stop diagnostics; a single reporter goroutine writes them to the pipe.
Exit joins its writes only after access-line accounting, within the exit budget.
The stop-report queue can also overflow or abandon lines at that bound, including reports from document shutdown.
At its exit deadline a stop gives up the background jobs that still run, and logs `dispatch: stopped waiting for background work at the exit deadline`: `waiting_for` names the job that held it, and `connections_in_use` counts the connections in use.
A stop that one second later still waits, for example for a request in flight or for a step after the background jobs, logs `dispatch: the stop still waits after its exit deadline`: `waits_for` names what holds it, `waited` says for how long, and `connections_in_use` counts the connections in use of each pool but the health pool.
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

- Each frame of an event stream (the going-request and going-run streams, and the model-draft streams of a Rewrite and a Define) has one 10 s budget, which starts where the frame begins and covers its writes and its flush.
  The stream has no total duration bound, and a pause between its frames cuts nothing.

- Each streamed listing (`GET /api/v1/issues` without a page, and `GET /api/v1/projects/{key}/artifacts`) ends every write at its own bound, counted from the listing's start.
  The bound is 130 s unless `DISPATCH_ISSUE_STREAM_BOUND` sets another.
  The whole-answer budget does not apply to it once it writes; an error it answers before its first write is a whole answer.

- A socket upgrade is a whole answer until the connection is handed to the socket.
  Both sockets write their `101` after that, within 10 s; then `/ws/live` keeps its 10 s per-write bound, and `/ws/doc/{room}` keeps ygo's per-write bound.

The last budget a download or an event stream set covers what net/http still sends after its handler returns, the end of a chunked body included.

A write-deadline cut closes the connection.
The existing access-log line records `"cut":"write_deadline"` and `"aborted":true`.
Its `status` remains the status the handler sent, never `499` for that cut, even if the failed write cancels the request.
This `cut` identifies a transport failure, not the historical-read selection recorded as `"cut":"as_of"` or `"cut":"token"`.
For a whole answer, `write_ms` measures milliseconds from header commitment to the handler's return.
The line is written after recovery and final flushing, so a failed final flush appears on that same line.
The deadline does not reach the next request on a reused connection.
When a request body has not reached its end when the answer's header reaches net/http, net/http reads and discards the rest as the header goes out, or as the answer ends; that read ends at the answer's own deadline.
Where the API's drain before its answer set its own 60 s read deadline and kept it, that read ends at the earlier of the drain's deadline and the answer's own, and a body whose read failed is not read again before the answer, which says `Connection: close`.
A request whose handler aborts with `http.ErrAbortHandler` or panics after its header, or whose answer fails a write, stops that read and its writes at once, and its connection closes.
A panic recovered to the fixed 500 before its header ends as other answers do: the 500 is an answer with its own deadline.
A cut request still has one access-log line, its own.

## Read deadline

A `GET` or `HEAD` whose answer's header has not reached net/http 20 s after the answer boundary received it ends there.
Its request's context ends with the deadline as its cause, so a database call it started returns at once and Postgres cancels the statement.
The client gets `503` with `Retry-After: 1`, `Cache-Control: no-store` and a refusal whose `code` is `REQUEST_TIMEOUT` and whose `error` names the bound that ended the read.
Under `/api/v2` and `/api/internal` that refusal is a problem, as [API errors](/legion/dispatch/server/api-errors/) says.
It carries the headers that Dispatch puts on every answer to that request, as the fixed 500 below does.
Dispatch's TypeScript clients send the `GET` again after that answer.

The deadline does not reach these answers:

- an answer from the moment its handler declares it a download, an event stream, a streamed listing or a socket upgrade;
  before that moment the 20 s holds, except that a streamed listing declares a bound of its own at its start (below) and names itself only at its first write, so an error before that write is a whole answer;

- a request of any other method, an upload among them;

- a read whose route declares a bound of its own: from that declaration the read ends at the declared bound, with the same 503 naming that bound.

A route declares its own bound where its code bounds the work before its answer begins longer than 20 s, 5 s past that bound so that its own bound ends the work first, with the answer it gives today:

| Read | Declared bound | From |
| --- | --- | --- |
| `GET /api/v1/issues/{key}` and `GET /api/v2/issues/{key}` at a past time | 145 s | the handler's start |
| `GET /api/v1/priorities` and `GET /api/v2/priorities`, unless `summary` | 75 s | before the read of the live priorities, and again before the statement that reads the work under them |
| a file version's file-store open | 35 s | right before the open |
| `GET /api/v2/repositories/{owner}/{repo}/forward-merge` | 305 s | the handler's start and again before the conflict worker's call |
| the GitHub proxy's reads, `GET /api/github/rest/...` | 35 s | before each shared read, of which a request can have two |
| `GET /api/v2/agents/pods`, and `GET /api/v2/agents` with `include=pod` | 35 s | before the read of the pods' bindings, and again before the pods' series read |
| the agents list, `GET /api/v2/agents/states` and the subscribers reads, where the caller's sight of an agent depends on its pod | 35 s | before the read of the pods' bindings |
| `GET /api/v2/repositories/{owner}/{repo}/snippet` | 35 s | before the refresh of a linked GitHub token that has expired, and again before that refresh's request to GitHub, before the file's read and before each new check of the repository's authority |
| the streamed issue listing, `GET /api/v1/issues` without a page | its own bound plus 10 s | the start of its own bound; with `pinned=true`, also before the read of who is asking |
| the streamed document listing, `GET /api/v1/projects/{key}/artifacts` | its own bound plus 10 s | the start of its own bound, after the read of the project |

A route whose answers production's access log showed reaching their header after more than 20 s declares at least twice its longest such time, before its first database read.
The `/api/v2` route that makes the same read declares the same bound.
So does `GET /api/v2/issues/{key}/close`, which compares the issue's checks with GitHub as the results read does:

| Read | Declared bound |
| --- | --- |
| `GET /api/v1/issues/{key}` and `GET /api/v2/issues/{key}` | 90 s |
| `GET /api/v1/issues`, `GET /api/v2/issues` and `GET /api/v2/projects/{key}/issues` at a past time | 77 s |
| `GET /api/v1/issues/{key}/comments` at a past time | 118 s |
| `GET /api/v1/issues/{key}/results`, `GET /api/v2/issues/{key}/checks` and `GET /api/v2/issues/{key}/close` | 208 s |
| `GET /api/v1/people/{login}/nodes` and `GET /api/v2/nodes` | 80 s |
| `GET /api/v1/references` and `GET /api/v2/references` | 80 s |
| `GET /api/v2/merge-bot/shadow` | 130 s |
| `GET /api/v1/artifacts/{id}/text` at a past time, and `GET /api/v2/artifacts/{id}` at a past time with `include=text` or `include=blocks` and no `version=` | 80 s |
| `GET /api/v1/artifacts/{id}/versions/{number}`, `GET /api/v2/artifacts/{id}/versions/{number}` and `GET /api/v2/artifacts/{id}` with `version=` | 100 s |
| `GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}` | 80 s |

With `include=timeline`, `GET /api/v2/issues/{key}` declares a bound of 20 s again right before it reads the timeline, the last part of its answer.

A declaration after the deadline has passed changes nothing: the handler's answer, download, stream or upgrade gets the 503 in its place.
So does whatever a handler answers after the deadline, a `200` among them, since the boundary cannot tell a complete answer from one whose reads the deadline cut.
A handler that does not watch its context runs on until it returns, and the 503 goes out then.
A panic keeps the fixed 500 below, with its ERROR line and counter.
An abort with `http.ErrAbortHandler` after the 503 has taken the answer's place, as compression aborts where its write is refused, leaves the 503 whole.

The access-log line records `"status":503`, `"code":"REQUEST_TIMEOUT"` and `"cut":"read_deadline"`, never `499` and with no `aborted`.
The `code` is the one the client got, also where the handler wrote another refusal that the 503 replaced.
In the `cut` field, `read_deadline` takes the place of a past-time read's `as_of` or `token`.
The deadline's 503 writes no ERROR line, and each ERROR line that a client's close skips is skipped when the deadline ends the request.
An ERROR line that a handler writes for an error of its own, not the deadline's cancel, is still written.
The deadline ends with its request and does not reach the next request on a reused connection.

## Handler panics

Every mount has recovery for unexpected panics on its request's handler goroutine.
Before the header reaches net/http, recovery discards the headers the handler set and sends one 500 with the fixed JSON body below.
Under `/api/v2` and `/api/internal` it sends the same `code` and `error` in a problem.
The 500 keeps the headers that Dispatch puts on every answer to the request: the `Link` to the API document or to the `/api/v2` route, `Deprecation`, `Dispatch-Token-Expires`, `Dispatch-Caller` and a `Connection: close` the server set.
A `Link` to a next page goes, since the page before it was not sent.
Its `Cache-Control` is `no-store` for a `GET` or `HEAD`, and `private, no-cache` for any other method.

```json
{"code":"INTERNAL","error":"internal server error"}
```

An existing access-log line records `"status":500`, `"code":"INTERNAL"`, `"aborted":true` and the fixed body's bytes.
After header commitment or a socket upgrade, recovery closes the connection without sending another status.
The existing line keeps the sent status and records `"aborted":true`.

The line reads one outcome of the answer: of the ones that happened, the highest in this list, whatever their order.

1. a panic recovered to the fixed 500: `"status":500` and `"aborted":true`, even if its 500 is then cut;

2. a write-deadline cut: the sent status, `"cut":"write_deadline"` and `"aborted":true`;

3. a panic after header commitment or a socket upgrade: the sent status and `"aborted":true`;

4. the read deadline's 503: `"status":503` and `"cut":"read_deadline"`, with no `aborted`;

5. a client close that the handler marked, or that ended one of the request's database statements: `499`, with no `aborted`;

6. an abort with `http.ErrAbortHandler` or a failed write: the sent status and `"aborted":true`.

So an unexpected panic or a cut outranks a client close, never `499`, while a client close outranks the abort it causes.
The panic's ERROR line and counter below do not depend on the outcome the line reads.

Recovery adds no access-log line to a mount that writes none.

Each unexpected panic writes one ERROR line, `dispatch: a handler panicked`, with the method, route, the panic's whole text and stack.
It increments `envoy_dispatch_handler_panics_total` once, with `answer="500"` for a precommit 500 or `answer="aborted"` after commitment or upgrade.
A panic with `http.ErrAbortHandler` writes no panic ERROR line or counter increment, and retains net/http's connection-abort behavior except after the read deadline's 503 (above).
The process continues serving other requests.
Recovery does not cover a panic on another goroutine.

## Handler error lines

A line with an `error.types` field must never hold the error's message, beyond the fixed words of `error.sentinel` and `error.refusal`, or a Postgres error's detail.
A line about a refusal carries the error's structured fields in its place: `error_types`, `sentinels`, the fields an error of the chain gives of its own, such as a rate limit's status and wait, `pg_code`, `pg_constraint` and `pg_table`, and `site`.
A line about a document that does not parse or read back must not quote it.
That text can be private, and a handler that formats an error with `%v` loses the chain that says which refusal it is.
To find the request of a handler's error line, match its `route`, where it has one, and the time to an access line of the same process; overlapping requests with one route and one status cannot be told apart.
