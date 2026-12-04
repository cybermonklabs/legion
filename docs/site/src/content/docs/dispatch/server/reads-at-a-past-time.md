---
title: Reads at a past time
---
## Reads at a past time

A read route of kind *answers* takes `as_of`, a past time, and answers what existed at that time, the cut, from the records that Dispatch keeps.
`as_of` is an RFC 3339 time with a date, a time and an offset, with or without a fraction of a second, such as `2026-11-10T12:00:00Z`.
A fraction of a second follows a period: RFC 3339 does not allow a comma there, though Go's `time.Parse` reads one.
The time in UTC is in the year 1 or later: PostgreSQL does not read an earlier year in a `timestamptz` literal.
Dispatch rounds it down to the microsecond, the precision of PostgreSQL (`asof.ParseCut`).
The description of each GET row in `GET /api/v1` and OpenAPI says how the route handles `as_of` and tokens with a cut (`asOfDescription` in `internal/dispatch/api/read_classes.go`).
A `/api/v2` row whose query the decoder reads does not document `as_of`.
For a route of kind answers it also says what the route answers at a cut (`readEntry.AtACut`), and names each member that its answer can leave out.
A route that is not a GET row does not document `as_of` and [refuses it](#request-refusals).

**Each GET row has one of three kinds** (`readEntry.AsOf`, `internal/dispatch/api/read_classes.go`), which the route's own declaration states in its read class: `routeDecl.Read` in a route file, or `routeRow.Read` in the row file of an `/api/v2` row.
`register` refuses to mount a GET row whose declaration leaves the kind unset, as it refuses a row with no read class.
It also refuses `asOfCaller` on each row but `GET /api/v1/whoami` and `GET /api/v2/me`, a row of kind answers whose read class has no `AtACut`, and a row of another kind whose read class has one.

- *Answers* (`asOfAnswers`): the route answers `as_of` and the cut of a read-only token.
  The descriptions on the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) name the members each of these routes can leave out.
  Each declares `as_of` on its query struct (`internal/dispatch/api/routes_shapes.go`), but `GET /api/v1/search`.
  A client sends a search at a cut to `GET /api/v1/search/results`, as it sends there each member that `GET /api/v1/search` does not declare (`everyBuildReadsSearch`, `packages/contracts/src/dispatch-api-constants.ts`).
  `TestEveryAnswersRouteDeclaresAsOfInTheOpenAPIDocument` holds the committed OpenAPI document to these declarations.

- *No history* (`asOfNoHistory`): each other GET row but whoami and `GET /api/v2/me`, every `/api/v2` row among them: `/api/v2` stands at main's freeze (R2 of dispatch://INFRA-4071/spec).
  Such a route answers the present only, and refuses `as_of` with `400 AS_OF_NOT_SERVED` before its handler runs.
  A `/api/v2` row whose query the decoder reads declares no `as_of`, and refuses it with `400 QUERY_KEY_UNKNOWN` instead, as it refuses every key it does not declare.
  A read of this kind (`readWritesNothing`) refuses a read-only token that carries a cut with `403 AS_OF_TOKEN_NOT_SERVED`.
  A GET that writes refuses each read-only token with `403 READ_ONLY_TOKEN`, a token that carries a cut too.
  The reference graph (`GET /api/v1/references`, `GET /api/v1/issues/{key}/references`), an issue's coverage, the live sessions (`GET /api/v1/agents`), the credential requests, the read marks (`GET /api/v1/me/replies`) and the search coverage are of this kind, because no record keeps their past.

- *Caller* (`asOfCaller`): `GET /api/v1/whoami` and its `/api/v2` successor `GET /api/v2/me`.
  Each describes the caller now.
  Whoami refuses `as_of` with `400 AS_OF_NOT_SERVED`, except from a read-only token that carries a cut, whose `as_of` Dispatch does not read; `GET /api/v2/me` refuses it with `400 QUERY_KEY_UNKNOWN`.
  Each answers a read-only token that carries a cut, and its `cut` member names that cut.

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
At a cut the text route serves the newest version's markdown in the form the request reads (with or without `Dispatch-Asks: 1`), with its `asks` read the same way.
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

[`asof.AbsentFields`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/asof/absent.go) defines the JSON pointers and reasons for each route.
These are the reasons the records cannot give the fields:

- The route roster and the Envoy listener keep no past state, so a route's status and holder and a claim holder's liveness are left out.

- The reference graph keeps no history, so the counts of nodes that reference an item, the references of a block, and the link of an ask hit whose block is in a document that changed after the cut are left out.

- The component model keeps no history, so the members of an explicit component attachment are left out.

- No event records the field: the design gates, the snoozes, a block's token, embedding and place, the id of an untyped block of a version that `document_indexed_versions` does not hold, the ids of a table's rows and cells, a document version's token where Dispatch stored none (all before 2026-11-03), and the state of a delivery attempt that no receipt or reply event dates.

- `pull_request_heads` keeps only the present state of each pull request, so an issue read at a cut leaves out its pull request.

- No event dates the orphaning of a comment's anchor that an accept or a reject of a suggestion recorded before its `409 ANCHOR_ORPHANED` appended a `comment.anchor_refreshed` of its own, or that a delete of the suggestion recorded: only an anchor refresh event dates an orphaning (`asof.CommentAnchorsOrphanedNotGivenStatement`).
  So whether the anchor's mark was gone is left out at a cut where the comment's newest event gives the anchor as not orphaned and the record shows it orphaned before the comment's next event, with no refresh that dates it.
  A delete that orphaned the anchor itself has the field left out too at each cut before it: the record does not tell it from an older `409` before the delete.

- The backfill of anchor blocks (`backfill-anchor-blocks`, `docs.Service.BackfillAnchorBlocks`) writes the block id into a comment's or an ask's anchor that names none, an anchor written before anchors named their block, with no event.
  So where the anchor of the item's newest event at the cut names no block, the record next after the cut decides: the item's first state event after the cut, or its row where no such event follows (`asof.CommentAnchorBlocksNotGivenStatement`, `asof.AskAnchorBlocksNotGivenStatement`).
  Where that record names a block, the anchor's `block_id` is left out at the cut, and so is the `anchor_block` that the read of one comment or one ask gives, which depends on it.
  Where it names none, the answer keeps the unpinned anchor from the event at the cut.
  A `block_id` that the newest event at the cut names is given as that event holds it, and no answer at a cut reads the id from the row.
  An event log's events keep the anchor that each event wrote, which is each event's own record.

- The boot fill of review hashes (`docs.FillReviewContentHashes`) writes `content_sha256`, and `content_sha256_source` as `backfill`, into a review written before reviews held the hash of the bytes they approve, with no event.
  No record gives the time of the fill, so no record gives whether the review held its hash at a cut.
  So where the source of a document's latest review is `backfill`, an answer at any cut, before the fill or after it, leaves both out of the document's approval.
  An approval whose review its insert pinned (`insert`) gives both at a cut, and one whose review holds no hash gives neither.
  `GET /api/v1/artifacts/{id}/reviews` answers no `as_of`, and an event log's review events keep their own payload, which the fill does not change.

- The restore of a decided ask's wording (`docs.Service.RestoreDecidedWordings`) writes its question, options, `multiple` and urgency with no event.
  So these four are left out at a cut where the wording of the ask's newest event at the cut is not the wording just after it by the record: the previous wording of its next edit, the wording of its next other event, or the row's (`asof.AsksWordingUnknownStatement`).
  So is each member that an answer draws from that wording: the question's tree, which an answer carries for a request that sends `Dispatch-Trees: 1` (the trees of the options go out with the options), the question of the ask that an agent's answer is on, and the snippet of an ask hit of a search, with its tree.
  An event log's ask events keep their wording, which is each event's own record.
  `GET /api/v1/asks/open` leaves out no wording: the restore writes only an ask decided before the edit that it undoes, so the record gives the wording of each ask open at the cut.

- A check's version and digest, and whether a check's words moved after a result, come from the block index, which can be written after the version is saved: a write leaves it to the block-index reconciliation for a version of more than 2,000 blocks or whose tree does not render as its markdown, and the reconciliation re-indexes a version in place.
  No record gives the time of that write, so an answer at any cut leaves out each check's `version` and `sha256` and each result's `check_words_moved`, whatever the block index holds.

- An ask's part ids and revision: no writer stores them in an ask's events, so no record gives them at a cut.
  So every answer at a cut that gives an ask, and an event log's ask events, leave them out, whether or not the ask changed after the cut.

- The person an ask waits on comes from a project default from before the first event of that default.

- A migration filled an approval request's documents with no event, for an ask whose newest event at the cut is older than 2026-11-04T16:42Z.

- The body of a post that its author deleted after the cut, and a body that its event cut at 32,000 UTF-16 units and that an edit replaced after the cut, before `post_body_history` began.

- The block that a reply names: its text, whether it is removed, and the tree of its text, which an answer carries for a request that sends `Dispatch-Trees: 1`.
  The block index keeps no record of the blocks of a comment or a message at the cut, and the block-index reconciliation rewrites them with no event (`refs.IndexOwedItemBlocks`), dated by the post's own last edit.
  So these three are left out for a reply to a comment or a message, whether or not the post changed after the cut.
  The block of a post deleted at any time reads removed with no text, and none of the three is left out.
  A reply to a part of an ask leaves the three out too, since no record gives an ask's part ids and revision at a cut.

- An agent's answers at a cut count an event that a person wrote in the window the request asks for, and whose `published_destinations` hold the session's topic, only where the event's `published_at` is at or before the cut.
  The outbox records when it settled an event (`published_at`), not when it published the event to each topic, so no record gives whether the session's topic had an event that the outbox settled after the cut, or has not settled.
  Where the window holds such an event, the answer leaves out both `items` and `total`, and names `/items` and `/total` (`sessionanswers.ErrPublicationAtCutUnknown`).

- A GitHub read now: what each check is compared with, whether a pass stands, the CI result, and where a result's commit stands.

- The program's current deploy, read now: whether a result of a check of production or of the graph, read after merge or on the default branch, counts (`not_counted`).

## Read-only tokens with a cut

A [read-only token](/legion/dispatch/server/credentials-and-scopes/#read-only-tokens) with a cut (`model.Credential.Cut`, the broker's `as_of`) reads at that cut.
On a route of kind answers, Dispatch answers as of the token's cut, whatever `as_of` the request sends (none, an earlier one or a later one), and reads no `as_of`.
It does not compare the token's cut with `now()`, because the broker refuses a cut later than the trade.
`GET /api/v1/whoami` and `GET /api/v2/me` describe the token and name its cut.
Each other read of the read class, and `GET /ws/live`, answer `403 AS_OF_TOKEN_NOT_SERVED` (`contracts.DispatchAsOfTokenNotServed`) before the handler runs, with the message `this token reads Dispatch as of <cut>; <route> holds no past answer`.
The live socket checks the cut before it gives `READ_ONLY_TOKEN`.
A route outside the read class answers the token `403 READ_ONLY_TOKEN`, as it answers each read-only token.

## Request refusals

- `400 INVALID_AS_OF` (`contracts.DispatchInvalidAsOf`): an `as_of` that is not an RFC 3339 time with a date, a time and an offset, a comma before the fraction of a second, a time before the year 1 in UTC, a cut later than the database's `now()`, or an `as_of` that the request sends more than once.
  A query that names `as_of` (a pair whose key, as sent or decoded, is `as_of`) and does not decode is refused the same, because the pair that `url.ParseQuery` drops can be the `as_of`.
  Examples are `as_of=%zz`, an `as_of` whose value ends in a `%` that escapes nothing, and an `as_of` pair that holds a semicolon.
  A route that does not answer `as_of` refuses such a query with `400 AS_OF_NOT_SERVED`, as it refuses every `as_of`.
  A query that names no `as_of` is served as before, whatever else in it does not decode.

- `400 AS_OF_NOT_SERVED` (`contracts.DispatchAsOfNotServed`): an `as_of` sent to a route that does not answer it, with the message `as_of: <route> holds no history; it answers the present only`.
  A route of kind answers gives the same code for a filter that the records at the cut cannot evaluate, and names that filter: `route_status` and `pinned` on `GET /api/v1/issues`, whatever their value, and `at` on `GET /api/v1/issues/{key}/results`.
  `GET /api/v1/issues/{key}/asks`, `GET /api/v1/issues/{key}/comments` and `GET /api/v1/issues/{key}/messages` give it for `order`, whatever its value, because a page of threads (`?order=activity`) is answered at the present only (`refuseThreadPageAtCut`).

- `403 AS_OF_TOKEN_NOT_SERVED`: a [read-only token with a cut](#read-only-tokens-with-a-cut), on a read that holds no past answer.

- `409 AS_OF_SEARCH_NOT_FILLED` (`contracts.DispatchAsOfSearchNotFilled`): a [search at a cut](#search-at-a-cut) that the fill of the keyword table has not reached.

## Search at a cut

`GET /api/v1/search` and `GET /api/v1/search/results` run a past-time statement of their own at a cut (`search.go`).
The keyword legs of issues, comments, messages and asks read the [keyword table of past text](/legion/dispatch/server/search/) through `store.TextVersionsAt` and rank and cut snippets from the text at the cut.
The document leg reads each document's newest `artifact_versions` row at the cut and tests the `search` vector of that row.
It reads a document whose newest version at the cut is its newest version now through `document_search`.
The meaning legs use the window of an item only when the item did not change after the cut, and the window was embedded at or before the cut with the query's model.
A post deleted after the cut gives no hit and no snippet.
If a wording restore [left no event](#fields-left-out-at-a-cut), the keyword leg finds the ask by the wording of its newest event at the cut.
Its hit leaves out its `snippet`, and its `snippet_tree` for a request that sends `Dispatch-Trees: 1`, and names them in `Dispatch-As-Of-Absent`.
The meaning leg keeps the window of an ask only where the ask's text at the cut is its present text, so it does not find such an ask while its present text is the wording that the restore gave back.
A search at a cut does not broaden a query that matches nothing, because the term statistics count only the present text.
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
An agent host's own poll sends `since` 72 hours before the present (`packages/envoy-client/src/session-answers.ts`).
So under a token that carries a cut, that poll gets the items from that time to the cut, which are none when the cut is more than 72 hours old, and it is never refused.
At a cut, `GET /api/v1/asks/open` counts each `age_seconds` from the cut.

**Two members already named `as_of`** keep their meaning: the database time at which the answer stands.
`GET /api/v1/asks/open` answers `as_of`, and at a cut that member is the cut.
`GET /api/v1/me/replies` answers `as_of`, the time of the snapshot that Mark all read passes back, and that route keeps no history and refuses the parameter `as_of`.
Neither member tells a client that Dispatch read at a cut, because a build before this change sends them too.
Only `Dispatch-As-Of` does.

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

