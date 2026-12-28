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
The route then runs its present statements under the cut (`asof.WithCut`), and the decorator that the server composes over its pool binds each statement to the cut (`asof.Decorate` and `asof.Bind`, `internal/dispatch/store/README.md`).
So a read at a cut applies the filters, the joins, the order and the pages of the read at the present, and the `person` scope holds it in the same way.
Each statement that the decorator binds at a cut must be a read: `asof.Bind` refuses any other statement but one that begins with `set`, `show`, `savepoint`, `release` or `rollback`, which it passes unchanged unless its form can lead out of the read-only transaction (`pgmigrate.LeavesReadOnly`) or it fails a check every statement must pass (one statement, a text PostgreSQL's lexer takes, no `U&"..."` identifier), and the decorator refuses at a cut each connection that the pool hands out and each copy (`asof.RefusedAtCutError`).
The database holds each of them to reading too: the decorator runs every statement at a cut in a read-only transaction, so PostgreSQL refuses a read that calls a function that writes, such as `nextval`, which `asof.Bind` passes.
That costs a statement of `Query`, `QueryRow` or `Exec` two round trips more, and a batch one round trip for each of its statements (`internal/dispatch/store/README.md`).
The pools beside the shared one either send through the same decorator or give no connection at a cut (`internal/dispatch/store/README.md`).
A read at a cut reads a table outside the shadows only where that table is a base table that a shadow reads, where `asof.MachineryTables` or `asof.CutReadTables` lists it with its reason, or where `pg_partition_tree` gives it as a partition of a listed table, as `text_trees_v<N>` is of `text_trees`.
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
It keeps each recorded result but omits `not_counted` where qualification depends on the current deploy or on the issue's current workflow steps, selected plan or role holders.
An absent-job result whose recorded role is empty or `acceptance` still gives its role-only reason for not counting, even when the same check block now reads the live deploy.
With `results=standing` the read at a cut leaves out only results that are known not to count, and never the newest: it reads none of what decides which of the others stood.
A [search at a cut](/legion/dispatch/server/search/) still stores its record.
It removes the cut from the context for that write (`asof.WithoutCut`), since the decorator refuses writes at a cut.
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

Each route's declaration lists the JSON pointers the route can omit at a cut (`AbsentFields`, in the route's file under `packages/envoy/internal/dispatch/api`), and the `Reason*` and `reason*` constants of [`asof`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/asof/absent.go) explain why the records cannot supply them.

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
Its keyword statement has the same 15 s bound as a search of the present, and its meaning statement 9 s of it.
A meaning statement that runs out falls back to the keyword statement at the cut under the other 6 s (`searchBoundsAtACut`, `search.go`), so its two statements together run within the 15 s.
It keeps that split whatever `DISPATCH_SEARCH_HEDGE_AFTER` is: the keyword statement that setting starts beside a running meaning statement is a search of the present's alone (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)).
The keyword statement at a cut reads the keyword table of past text and took 2.9 s on production's data, where a search of the present gives its fallback 1 s.
While the meaning statement at a cut held the whole 15 s, such a search on production answered `503 SEARCH_TIMEOUT` and found nothing, and a fallback of 1 s after it cannot hold a keyword statement of 2.9 s.
As at the present, a nonempty fallback page is answered with `degraded: "meaning_timeout"`, and an empty or failed one with `503 SEARCH_TIMEOUT` (`GET /api/v1/search` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
That 503's message names the bound that ran out, 9 s for the meaning statement at a cut.
Before the fill of the keyword table reaches the cut, a search at that cut is `409 AS_OF_SEARCH_NOT_FILLED`, and it reads no row.
Where the fill has reached a time, its message names that time, and so does the `Dispatch-As-Of-Filled-Through` header (`contracts.DispatchAsOfFilledThroughHeader`).
Where the fill has reached no time yet, its message says so, and the answer carries no such header.
While the fill's cursor row records rules older than `store.TextVersionsRules` (2), the fill has reached no time: the fill first reads again the `message.edited`, `comment.deleted` and `message.deleted` events that the first rules passed.

**Windows count from the cut.**
At a cut, `GET /api/v1/agents/{session_id}/answers` takes `since` as 72 hours before the cut when the request sends none.
It refuses a `since` more than 7 days before the cut with `400 INVALID_QUERY`, and answers no item for a `since` after the cut.
An agent host's own poll sends `since` 72 hours before the present, and no `since` where the list it keeps was answered at a cut or a read since then was answered with the list left out at one (`readSessionAnswers`, `packages/envoy-client/src/session-answers.ts`).
A read answered at a cut when it asked at the present, or at the present when it asked at a cut, asks again at once as it was answered.
So under a token that carries a cut, that poll gets the items of the 72 hours before the cut, and it is never refused.
At a cut, `GET /api/v1/agents/{session_id}/answers` reads the rows of `event_recipients` and the delivery intents under the rules that `asof.CutReadTables` states for them.
A row that a write recorded at its event's commit counts where the events shadow holds that event.
A row that the outbox's lookup path or the catch-up pass recorded, for an event that an older build wrote or published, counts only where the event's `published_at` is at or before the cut, whenever the row was written: the lookup path writes a session's row once its copy reached the session, while the event can still owe other copies, and the catch-up pass writes the rows of unpublished events too.
A delivery that a post's own write committed (its create, or an edit that adds a mention) counts where its intent was created by the cut and its attempt had no receipt at or before the cut, whatever it ended in.
A message's such delivery also counts where its only receipts by the cut are those of attempts that a Retry in another mode replaced, until a later attempt has one.
A `/` or `!` command that a person sent to the session itself, outside a broadcast copy's thread, whose newest attempt by the cut is a steer or an aside, has the `command_outcome` `not_known` while it counts so.
A delivery the listener took counts where its receipt is at or before the cut, and a delivery that any other Retry or an older build opened counts only so.
With `command_outcomes=true`, an accepted command whose attempt had failed by the cut with a recorded outcome or a recognized stopped receipt counts too.
So the answer gives its items and its total at every cut, and leaves out only the question of an item's ask whose wording at the cut no record gives.
At a cut that route answers no `cursor`, and a read with `after` answers no change and the cursor it was given: nothing changes after any point of a cut.
At a cut, `GET /api/v1/asks/open` counts each `age_seconds` from the cut.

**Cursor recovery during a rollout.**
At the present, a v1 answers read with no `max_chars` returns an opaque cursor whose format identifies the membership rules, where its wait of up to a second for the event log's horizon proved that horizon.
Otherwise it answers its present list with no cursor, and the consumer reads the whole list again for its next read.
A server refuses a well-formed cursor from the older rules with `409 ANSWERS_CURSOR_STALE`; malformed input remains `400 INVALID_QUERY`.
An older server refuses a cursor from these rules with `400 INVALID_QUERY`.
After either incompatible-cursor refusal, the consumer reads the whole list without `after` and replaces its cached items and cursor with that response, rather than merging it into the previous list.
Requests that alternate between builds can require repeated full reads until the rollout ends.
An older build's process that changes a delivery attempt or a delivery intent with no receipt or event is not seen by an after read until the session reads its whole list again.
For example, an older build's reply to a mention writes no receipt, so where a successor session wrote its `comment.answered`, the original session's after read misses the mention.
The v2 route returns full pages and takes no `after` cursor.
The agent host's `readSessionAnswers` also requests a full list with `maxChars`, so it uses no incremental-cursor recovery.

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

