---
title: Reads at a past time
---
## Reads at a past time

A read route of kind *answers* takes `as_of`, a past time, and answers what existed at that time, the cut, from the records that Dispatch keeps.
`as_of` is an RFC 3339 time with a date, a time and an offset, with or without a fraction of a second, such as `2026-11-10T12:00:00Z`.
A fraction of a second follows a period: RFC 3339 does not allow a comma there, though Go's `time.Parse` reads one.
The time in UTC is in the year 1 or later: PostgreSQL does not read an earlier year in a `timestamptz` literal.
Dispatch rounds it down to the microsecond, the precision of PostgreSQL (`asof.ParseCut`).
The description of each GET row in the generated API reference says how its declared read class handles `as_of` and tokens with a cut (`asOfDescription` in `internal/dispatch/api/read_classes.go`), other than the reads of several records, which answer no `as_of` themselves: their row's own description says how each member read answers `as_of` and a token that carries a cut (`asOfMemberReadsDescription`).
A decoded row that declares no history does not document `as_of`.
The [HTTP API](/legion/dispatch/reference/api/) and [HTTP API v1](/legion/dispatch/reference/api-v1/) references are generated from the mounted declarations; a route's own read class, not its version or an assumed successor policy, decides whether it serves a cut.
For a route of kind answers it also says what the route answers at a cut (`readEntry.AtACut`), and names each member that its answer can leave out.
A route that is not a GET row does not document `as_of` and [refuses it](#request-refusals).

**Each GET row has one of four kinds** (`readEntry.AsOf`, `internal/dispatch/api/read_classes.go`), which the route's own declaration states in its read class: `routeDecl.Read` in a route file, or `routeRow.Read` in the row file of an `/api/v2` row.
`register` refuses to mount a GET row whose declaration leaves the kind unset, as it refuses a row with no read class.
It also refuses `asOfCaller` on each row but `GET /api/v1/whoami` and `GET /api/v2/me`, `asOfMemberReads` on each row but the two reads of several records, a row of kind answers whose read class has no `AtACut`, and a row of another kind whose read class has one.

- *Answers* (`asOfAnswers`): the route answers `as_of` and the cut of a read-only token.
  The descriptions on the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) name the members each of these routes can leave out.
  Each declares `as_of` on its query struct (`internal/dispatch/api/routes_shapes.go`, or `commentReadQuery` in `internal/dispatch/api/comment_queries.go` for `GET /api/v1/comments/{id}`), but `GET /api/v1/search`.
  A client sends a search at a cut to `GET /api/v1/search/results`, as it sends there each member that `GET /api/v1/search` does not declare (`everyBuildReadsSearch`, `packages/contracts/src/dispatch-api-constants.ts`).
  `TestEveryAnswersRouteDeclaresAsOfInTheOpenAPIDocument` holds the committed OpenAPI document to these declarations.

- *No history* (`asOfNoHistory`): each other GET row but the caller rows and the reads of several records, including the `/api/v2` rows in this build.
  Such a route answers the present only, and refuses `as_of` with `400 AS_OF_NOT_SERVED` before its handler runs.
  A `/api/v2` row whose query the decoder reads declares no `as_of`, and refuses it with `400 QUERY_KEY_UNKNOWN` instead, as it refuses every key it does not declare.
  A read of this kind (`readWritesNothing`) refuses a read-only token that carries a cut with `403 AS_OF_TOKEN_NOT_SERVED`, except for a [caller-introspection route](/legion/dispatch/server/credentials-and-scopes/#caller-introspection), which answers with no cut.
  A GET that writes refuses each read-only token with `403 READ_ONLY_TOKEN`, a token that carries a cut too, unless it is a caller-introspection route.
  The reference graph (`GET /api/v1/references`, `GET /api/v1/issues/{key}/references`), an issue's coverage, the live sessions (`GET /api/v1/agents`), the credential requests, the read marks (`GET /api/v1/me/replies`) and the search coverage are of this kind, because no record keeps their past.

- *Caller* (`asOfCaller`): `GET /api/v1/whoami` and its `/api/v2` successor `GET /api/v2/me`.
  Each describes the caller now.
  Whoami refuses `as_of` with `400 AS_OF_NOT_SERVED`, except from a read-only token that carries a cut, whose `as_of` Dispatch does not read; `GET /api/v2/me` refuses it with `400 QUERY_KEY_UNKNOWN`.
  Each answers a read-only token that carries a cut, and its `cut` member names that cut.

- *Member reads* (`asOfMemberReads`): the reads of several records, which run other rows' single reads.
  Such a route keeps no history of its own and answers no `as_of`: it decodes its query, so it refuses `as_of` with `400 QUERY_KEY_UNKNOWN`, as it refuses every key it does not declare.
  It puts no cut on its own context and refuses no read-only token that carries a cut before its members run.
  Each member answers what its single read answers that caller: at the token's cut where that read answers `as_of`, and with `403 AS_OF_TOKEN_NOT_SERVED` in the member's own body where it holds no history.

A route of the route table that is not a GET row refuses `as_of` with `400 AS_OF_NOT_SERVED` too, or with `400 QUERY_KEY_UNKNOWN` where the decoder reads its query.
`GET /ws/live` and `/ws/doc/{room}` are not rows of the table, and `asOfGate` does not read their `as_of`.
A token that may read a route may send `as_of` to it, a read-only token with no cut included.

**How a read at a cut runs.**
`asOfGate` (`internal/dispatch/api/server.go`) is the one reader of `as_of`.
It runs inside the read-only gate, and outside the row's scopes, the prefix layer, the stored-text check and the keyed layer.
On a route of kind answers it reads the database's `now()` once, and refuses a cut later than that time.
It resolves the caller before it puts the cut on the context, because a resolution can write the caller's own bookkeeping.
The route then runs its present statements under the cut (`asof.WithCut`), and the store binds each statement to the cut (`store.Pool` and `asof.Bind`, `internal/dispatch/store/README.md`).
So a read at a cut applies the filters, the joins, the order and the pages of the read at the present, and the `person` scope holds it in the same way.
Each statement that the shared pool binds at a cut must be a read: `asof.Bind` refuses any other statement, and the pool refuses at a cut each connection that it hands out and each copy (`RefusedAtCutError`).
The database holds each of them to reading too: the shared pool runs every statement at a cut in a read-only transaction, so PostgreSQL refuses a read that calls a function that writes, such as `nextval`, which `asof.Bind` passes.
That costs a statement of `Query`, `QueryRow` or `Exec` two round trips more, and a batch one round trip for each of its statements (`internal/dispatch/store/README.md`).
The separate pools `Rooms`, `RoomAppends`, `Compaction` and `Horizon` check no cut, and send their SQL as the caller wrote it (`internal/dispatch/store/README.md`).
A read at a cut reads a table outside the shadows only where that table is a base table that a shadow reads, or where `asof.MachineryTables` or `asof.CutReadTables` lists it with its reason: `TestAPastTimeStatementReadsNoShadowedTableDirectly` fails on any other table.
A source that is not SQL (the live document room, the route roster, the Envoy listener, GitHub, the embedder) is read at a cut only through a branch of the route that reads it.
Which nodes the reader may see is read as it stands now (`refs.VisibleKind` and `refs.VisibleEnd` over `graph_nodes`, which keeps no history), so an answer at a cut gives no node that the reader may not see today.
An ask's answer state at a cut is the one its newest state event at the cut carries: the asks shadow names no ask node (`asksShadow`, `internal/dispatch/asof/shadows_asks.go`), so no read at a cut reads a tuple, and the shadow gives an ask whose row names its node its answer only while it is answered and its resolution only while it is resolved, as a read of the present gives that node's.
A document's approval at a cut first picks the requests whose state events at the cut name a document the read asks for (`asof.ApprovalAsksNamingDocuments`, through the index `events_approval_documents`), then reads each of them at the cut through the asks shadow (`openApprovalAsksAtCutStatement`, `internal/dispatch/api/reviews.go`).
The shadows still give each request's state, the documents it names with their versions, and whose turn it is, so a request closed now, or one that no longer names a secondary document, still matches at a cut where it was open and named that document.
A request whose newest state event at the cut was written before approval requests held a documents list matches by its one document (`approval.artifact_id`), and the answer names that approval's `documents` in `Dispatch-As-Of-Absent`.
At a cut the text route serves the newest version's markdown in the form the request reads (with or without `Dispatch-Asks: 1`), with its `asks` read the same way.
Where that newest version stores no markdown, no bytes and no hash, its row names no type, so it is no text, an empty one least of all.
The text route, the block routes by slug and `GET /api/v1/issues/{key}/results`, for the issue's Verification document, then refuse the read at that cut as `GET /api/v1/artifacts/{id}/versions/{number}` refuses that version (`bytelessVersionRefusal`): `500 FILE_MISSING`, or `503 FILE_STORE_UNAVAILABLE` where no file store is configured.
A version that stores the empty markdown reads as the empty document it is.
At a cut, `GET /api/v1/issues/{key}/results` also reads nothing from GitHub, and writes no pull request head, no branch commit and no event.
A [search at a cut](/legion/dispatch/server/search/) still stores its record.
It removes the cut from the context for that write (`asof.WithoutCut`), since the shared pool refuses writes at a cut.
The search record stores the cut as its `as_of` filter.

**The headers of an answer at a cut.**
Each answer (a `2xx` or a `304`) of a route of kind answers to a request at a cut carries `Dispatch-As-Of: <cut>` (`contracts.DispatchAsOfHeader`), the cut in UTC with six fractional digits.
A refusal carries no such header.
A build before this change ignores a query parameter that it does not know, and answers the present with no `Dispatch-As-Of`.
So a client refuses an answer to a request with `as_of` that does not carry the header (`AsOfNotAnswered`, `packages/envoy-client/src/dispatch-http.ts`).
An answer that leaves out members names each one once in `Dispatch-As-Of-Absent` (`contracts.DispatchAsOfAbsentHeader`), sorted, for example `/open_asks/*/referenced_by_count,/route_status` (`asof.HeaderValue`).
An answer that leaves out no member carries no such header.
The value is a comma-separated list of RFC 6901 JSON Pointers, in which `*` stands for each member of an array.
The answer leaves such a member out of its object, and never writes it as `null`, because `null` already means "none" on these answers.
A member whose payload key an older event does not have, because its column held nothing at that time, is not left out: the answer gives its default.

## Fields left out at a cut

[`asof.AbsentFields`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/asof/absent.go) lists the JSON pointers each route can omit at a cut, and the `reason*` constants in the same file explain why the records cannot supply them.

## Read-only tokens with a cut

A [read-only token](/legion/dispatch/server/credentials-and-scopes/#read-only-tokens) with a cut (`model.Credential.Cut`, the broker's `as_of`) reads at that cut.
On a route of kind answers, Dispatch answers as of the token's cut, whatever `as_of` the request sends (none, an earlier one or a later one), and reads no `as_of`.
It does not compare the token's cut with `now()`, because the broker refuses a cut later than the trade.
`GET /api/v1/whoami` and `GET /api/v2/me` describe the token and name its cut.
Caller-introspection routes answer with no cut.
Each other read of the read class that holds no past answer (`asOfNoHistory`), `GET /ws/live`, and `GET /ws/doc/{room}` for a broker-issued token, answer `403 AS_OF_TOKEN_NOT_SERVED` (`contracts.DispatchAsOfTokenNotServed`) before the handler runs, with the message `this token reads Dispatch as of <cut>; <route> holds no past answer`.
The reads of several records, `GET /api/v1/reference-reads` and `GET /api/v2/reference-reads` (`asOfMemberReads`), refuse no such token themselves: each member read answers it as its single read does.
Each socket checks the cut before it gives `READ_ONLY_TOKEN`.
A route outside the read class answers the token `403 READ_ONLY_TOKEN`, as it answers each read-only token, unless it is a caller-introspection route.

## Request refusals

- `400 INVALID_AS_OF` (`contracts.DispatchInvalidAsOf`): an `as_of` that is not an RFC 3339 time with a date, a time and an offset, a comma before the fraction of a second, a time before the year 1 in UTC, a cut later than the database's `now()`, or an `as_of` that the request sends more than once.
  A query that names `as_of` (a pair whose key, as sent or decoded, is `as_of`) and does not decode is refused the same, because the pair that `url.ParseQuery` drops can be the `as_of`.
  Examples are `as_of=%zz`, an `as_of` whose value ends in a `%` that escapes nothing, and an `as_of` pair that holds a semicolon.
  A route that does not answer `as_of` refuses such a query with `400 AS_OF_NOT_SERVED`, as it refuses every `as_of`.
  A query that names no `as_of` is served as before, whatever else in it does not decode.

- `400 AS_OF_NOT_SERVED` (`contracts.DispatchAsOfNotServed`): an `as_of` sent to a route that does not answer it, with the message `as_of: <route> holds no history; it answers the present only`.
  A route of kind answers gives the same code for a filter that the records at the cut cannot evaluate, and names that filter: `route_status` and `pinned` on `GET /api/v1/issues`, whatever their value, and `at` on `GET /api/v1/issues/{key}/results`.
  `GET /api/v1/issues/{key}/asks`, `GET /api/v1/issues/{key}/comments` and `GET /api/v1/issues/{key}/messages` give it for `order`, whatever its value, because a page of threads (`?order=activity`) is answered at the present only (`refuseThreadPageAtCut`).

- `403 AS_OF_TOKEN_NOT_SERVED`: a [read-only token with a cut](#read-only-tokens-with-a-cut), on `GET /ws/live`, on `GET /ws/doc/{room}` or on a read that holds no past answer other than the two identity reads and caller-introspection routes.

- `409 AS_OF_SEARCH_NOT_FILLED` (`contracts.DispatchAsOfSearchNotFilled`): a [search at a cut](#search-at-a-cut) that the fill of the keyword table has not reached.

## Search at a cut

`GET /api/v1/search` and `GET /api/v1/search/results` run a past-time statement of their own at a cut (`search.go`).
The keyword legs of issues, comments, messages and asks read the [keyword table of past text](/legion/dispatch/server/search/) through `store.TextVersionsAt` and rank and cut snippets from the text at the cut.
For the documents selected by [the past-time document keyword leg](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/search_as_of.go), that leg reads each document's newest `artifact_versions` row at the cut and tests the `search` vector of that row.
It reads a document whose newest version at the cut is its newest version now through `document_search`.
Only issues, asks and messages have meaning legs at a cut.
Those legs use an item's window only when the item did not change after the cut.
The window must have been embedded at or before the cut with the query's model.
Comments and documents keep their keyword legs, with no own-window meaning score or `block_id` on their hits.
A search at a cut of only comments, documents or both runs its keyword statement alone.
It takes no meaning slot and makes no embedding call, and its answer has no degraded marker even with no configured embedder.
The post legs read immutable ownership and author columns from present rows, and mutable filter columns from the shadows only when a filter uses them.
They read displayed anchors and ask blocks for the result page, and the ask and message meaning legs read the issue of the windows they keep after their walk, once for each issue.
The ask and message legs test each post once for all of its windows, and a search of one project tests that project's posts alone.
Every meaning leg tests whether the reader may see a window's item before it reads the item.
Each candidate limit counts only windows that pass its tests, with no separate cap on windows rejected before it.
A post deleted after the cut gives no hit and no snippet.
If a wording restore [left no event](#fields-left-out-at-a-cut), the keyword leg finds the ask by the wording of its newest event at the cut.
Its hit leaves out its `snippet`, and its `snippet_tree` for a request that sends `Dispatch-Trees: 1`, and names them in `Dispatch-As-Of-Absent`.
The meaning leg keeps the window of an ask only where the ask's text at the cut is its present text, so it does not find such an ask while its present text is the wording that the restore gave back.
Its keyword statement has the keyword half's 4.5 s bound, as a search of the present's has, and its meaning statement the same 4.5 s.
A meaning statement that runs out falls back to the keyword statement at the cut under 4.5 s of its own (`searchBoundsAtACut`, `search.go`), each statement in a transaction that ends within 5 s, so the two together run within 9 s.
It keeps that split whatever `DISPATCH_SEARCH_HEDGE_AFTER` is: the keyword statement that setting starts beside a running meaning statement is a search of the present's alone (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)).
The keyword statement at a cut reads the keyword table of past text and took 2.9 s on production's data, where a search of the present gives its fallback 1 s.
While the meaning statement at a cut held the whole 15 s, such a search on production answered `503 SEARCH_TIMEOUT` and found nothing, and a fallback of 1 s after it cannot hold a keyword statement of 2.9 s.
As at the present, a nonempty fallback page is answered with `degraded: "meaning_timeout"`, and an empty or failed one with `503 SEARCH_TIMEOUT` (`GET /api/v1/search` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
That 503's message names the bound that ran out, 4.5 s for the meaning statement at a cut.
Before the fill of the keyword table reaches the cut, a search at that cut is `409 AS_OF_SEARCH_NOT_FILLED`, and it reads no row.
Where the fill has reached a time, its message names that time, and so does the `Dispatch-As-Of-Filled-Through` header (`contracts.DispatchAsOfFilledThroughHeader`).
Where the fill has reached no time yet, its message says so, and the answer carries no such header.
While the fill's cursor row records rules older than `store.TextVersionsRules` (2), the fill has reached no time: the fill first reads again the `message.edited`, `comment.deleted` and `message.deleted` events that the first rules passed.

**A search at a cut whose exact statement runs out answers a capped read, newest versions first.**
A search by keywords at a cut, with `keywords_only` or by words alone, runs its exact statement (`searchAsOfQuery`, `searchAsOfKeywordQuery`) under the keyword half's 4.5 s (`exactReadBound`); where Postgres ends it at that bound while the caller still waits, the search runs the capped read in a transaction of its own, begun after the first ended, under 4.5 s again (`runCappedAtACut`), so each transaction ends within 5 s.
The capped page shows whenever the exact statement misses its bound: cold, after a restart or a failover, for any word, and warm for a common word, every day: on a copy of the keyword table at production's size (`SEED1`'s versions copied until its commonest word, `brab`, matched 68,639 of them), that word's exact statement took 4.5 s by words alone and 5.1 s by keywords alone at the median warm, and 72 to 92 s cold.
The capped read takes each arm's newest versions first (`readAsOfWindows`): for issues, comments, asks and messages the versions of the kind that started newest at or before the cut, of the project the search names or of every project, and for documents those made newest at or before the cut, in windows of 1,000 that grow four times at each step, until the arm holds 20 matches (`searchAsOfCappedDepth`), its window holds every version, or what is left of the bound no longer holds the next step and then the page statement's 1 s (`searchAsOfPageReserve`).
A step is taken to cost the longest step so far, and at least 1 s (`searchAsOfStepReserve`): nine round trips and two descriptions of statements the connection has not described, which run outside the bound the step's statements run under, so a step begun with little more than the page statement's 1 s left would leave that statement's own round trips running past the transaction's end (`TestACappedPassAtACutStartsNoWindowStepItsPageStatementCouldNotFollow`).
A window's statement reads the window through a bitmap of a newest-first btree, `search_text_versions_kind_started`, `search_text_versions_project_kind_started` or `document_search_created_at`, ANDed with the GIN index where the words are rare enough, with plain index scans and sequential scans off for that statement alone (`searchAsOfWindowSettings`): left alone, the planner read a common word's window of 16,000 versions on that copy with no index, testing the words on every version's vector, 42,638 TOAST blocks and 18 s cold; `work_mem` stays the server's, at whose 4 MB no window's bitmap went lossy.
Each step rolls back to its savepoint after its read, so the page statement plans under the transaction's own settings (`TestTheCappedReadsWindowStepLeavesTheTransactionsSettingsAsItFoundThem`).
The page statement (`searchAsOfCappedQuery`) then reads the matches found by key, ranks them among themselves as the exact statement ranks every match, and its `total` is the visible rows among them, always marked as a lower bound: `total_capped` is true, which `dispatch search` and the web show as `N+`.
That mark is the only sign a page is capped: the answer carries no `degraded` marker.
While one of the three btrees is missing or not valid, the page statement alone keeps each arm's first 20 matches in the order of the GIN indexes the exact statement reads, `search_text_versions_search` and `document_search_vector` (`asOfCappedIndexesReady`).
The depth is 20 matches an arm because the page statement's reads of each match's owner, visibility and text grow with it: on that copy, with every cache emptied and reads at 0.70 ms, the whole capped read with no bound took 1.2 to 2.1 s at depth 20 over the twelve searches measured (the common, a middling and a rare word, by keywords alone and by words alone, in one project and in every project), and 2.4 to 5.3 s at depth 100; warm it took 107 to 158 ms.
The capped page is the best-ranked of each arm's 20 newest matches at the cut, not an approximation of the exact statement's best-ranked page, which ranks every match.
Of the exact statement's first ten, run to completion, the capped page's first ten held none at the median over those twelve searches, at depth 20 and at depth 100 alike, since the exact page draws its best from up to 214,055 matches:

| Word (its matches by keywords alone, one project / every project) | Kept by keywords alone, one project / every project: depth 20, depth 100 | Kept by words alone, one project / every project: depth 20, depth 100 |
| --- | --- | --- |
| `brab` (80,727 / 214,055) | 0, 0 / 0, 0 | 0, 0 / 0, 0 |
| `tyog` (3,420 / 8,671) | 0, 1 / 0, 1 | 0, 0 / 0, 0 |
| `vierm` (447 / 1,025) | 3, 4 / 1, 4 | 1, 0 / 1, 1 |

Reading the exact statement in slices does not keep a common word within the bound, so the capped page stays.
On that copy, warm, the exact statement itself took 11 to 12 s for `brab` in every project, past its 4.5 s.
Cut by time into 2 to 8 slices, each in a transaction of its own, run back to back, it took as long as whole: 4.9 to 5.7 s in one project and 7.9 to 9.5 s in every project.
Run at once, only the one-project search fit 5.2 s (2.0 s at 4 slices), holding 4 of the shared pool's 63 connections (`sharedPoolSize`) for the whole read, and every project took 4.4 to 15 s; cold, one slice alone took 12 to 23 s at 8 slices.
So whenever the exact statement misses its bound, cold for any word and warm for a common word, the answer is the capped page: the best-ranked of each arm's 20 newest matches at the cut, its total marked `N+`.

**Windows count from the cut.**
At a cut, `GET /api/v1/agents/{session_id}/answers` takes `since` as 72 hours before the cut when the request sends none.
It refuses a `since` more than 7 days before the cut with `400 INVALID_QUERY`, and answers no item for a `since` after the cut.
An agent host's own poll sends `since` 72 hours before the present, and no `since` where the list it keeps was answered at a cut or a read since then was answered with the list left out at one (`readSessionAnswers`, `packages/envoy-client/src/session-answers.ts`).
A read answered at a cut when it asked at the present, or at the present when it asked at a cut, asks again at once as it was answered.
So under a token that carries a cut, that poll gets the items of the 72 hours before the cut, and it is never refused.
At a cut that route answers no `cursor`, and a read with `after` answers no change and the cursor it was given: nothing changes after any point of a cut.
At a cut, `GET /api/v1/asks/open` counts each `age_seconds` from the cut.

**A response member named `as_of`** is not proof that Dispatch read at a cut.
`GET /api/v1/asks/open` answers `as_of`, and at a cut that member is the cut.
`GET /api/v1/me/replies` answers `as_of`, the time of the snapshot that Mark all read passes back, and that route keeps no history and refuses the parameter `as_of`.
Present-time `GET /api/v2/asks` also answers `as_of`, from `statement_timestamp()` in its repeatable-read transaction ([`listAsksV2`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/v2_asks.go)).
That member adds no historical-cut support to the route.
A build before historical reads already sent the v1 members.
Only `Dispatch-As-Of` tells a client that Dispatch read at a cut.

**The error of a cut.**
Nothing records when a transaction committed.
So the cut compares the time at which the transaction of each record began: `events.created_at`, and the `created_at` of each append-only table, each the `now()` of the transaction that wrote the row.
Dispatch answers a cut at or before the database's `now()` whatever transactions are still open, so a write that began before the cut and committed after it reads as made at its start.
A priority tuple's `at` is its handler's clock, a time later than the start of its transaction, so its error is the length of that transaction.
Three measurements of production (INFRA-4620's plan, 2026-11-19) bound the error of a cut by the length of one write transaction.
The longest write request in a sample of the access log took 46,578 ms (`POST /api/v1/issues/{key}/results`), and a request's time bounds its transaction's time.
The sample was the write requests of at least 1 s from 2026-11-16 00:55Z to 2026-11-19 21:22Z, 20,000 lines, which is the most that Cloud Logging gives one read.
In the whole event log, the largest amount by which an event was older than an event with a lower id was 249 s (2026-10-26, `artifact.version`).
Within one issue, the largest amount by which an event was older than an event with a lower `seq` was 8.9 s.

At a cut, an issue's `closed_at` is the one that its newest `issue.created`, `issue.updated` or `issue.closed` at the cut gives, never the row's, and at a cut inside a close's own transaction it can be later than the cut.
A close written by a release older than the first one that answers `as_of` records there the start of its transaction, earlier than the stamp its row held by at most the length of that transaction, which is the error of a cut, so the answer does not leave `closed_at` out.

**What a read at a cut costs.**
`TestAsOfCostOnACorpusCopy` (`internal/dispatch/api/as_of_cost_test.go`) times the statements of the past-time reads against a copy of production's events, and skips unless `DISPATCH_ASOF_CORPUS_URL` names one.
`TestAsOfMeaningCostOnASyntheticCorpus` (`as_of_meaning_cost_test.go`) times a search with meaning on a corpus it makes up at production's counts, 1,647,646 windows of random vectors among them, and skips unless `DISPATCH_ASOF_SYNTHETIC_URL` names an empty database.
Each opens its database with `jit` off, as Cloud SQL runs: with `jit` on, compiling a search with meaning at a cut took 7.5 s of 8.3 s.
On a copy of 1,307,926 events in a gVisor pod (to 2026-11-27T09:05Z), the listing of every issue at a cut took, on its first run, 2.9 s at 2026-10-26T12:00Z (1,410 issues), 4.9 s at 2026-11-10T00:00Z (5,465 issues) and 12.7 s at the copy's newest event (14,289 issues), where the present listing of the 14,289 issues took 1.5 s, and 0.8 s as the median of three.
The listing names `issues` in about 11 places, and each reads the state of every issue through the shadow: its newest state payload, its claim, its `last_seq` and `updated_at` from its other events, and, through two recursive walks up its parents at the cut, its components and its repository, so its time grows with the issues at the cut.
The read of the issue with the most events took 1.3 s to 2.9 s on its first run at a cut, and 0.6 s to 0.8 s as the median of three where it ran three times, where the present read took 0.8 s on its first run and 0.2 s as the median.
A search at a cut ranks the matches of each kind of post on their rank first, and reads the post and its issue at the cut only for the rows that can enter the kind's first 100 (`searchAsOfBoundedPosts`); a filter of status, author or time, a query of excluded words alone, and a query whose plain words are all stop words read every match.
On a copy of 1,127,985 events in the pod, with PostgreSQL restarted before each query and the copy in the pod's page cache, a keyword search for the commonest word at the copy's newest event took 6.3 s on its first run and 5.7 s warm, a common word 2.9 s and 2.6 s, and no past-time first run took more than 6.3 s.
With the copy out of the page cache, each first run read its pages from the pod's disk and took up to 15.1 s, as the present search for the commonest word took 16.6 s there, against 4.8 s with the copy in the page cache.
A query of excluded words alone at the copy's newest event, which matches nearly every post, took 19 s warm.
On the synthetic corpus, on 16 vCPUs, vacuumed and analyzed as production's tables are, with each statement at a cut in a read-only transaction of its own, a search with meaning at a cut took at most 3.4 s on its first run after a restart of PostgreSQL and at most 2.9 s warm, against at most 8.3 s and 8.0 s at the present.
On its first run right after the build it took at most 2.9 s, and the present search at most 7.5 s.
Random vectors spread the HNSW graph unlike production's embeddings, so that is no measure of production's meaning arms, and the copy of the events holds no document text, so the document leg was timed on empty text.
Those synthetic-corpus times searched every kind with the document and comment meaning arms that a search at a cut no longer runs.

