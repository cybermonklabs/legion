---
title: A large test database
---
## A large test database

By default `go run ./cmd/dispatch-seed` fills an empty database with the original statement-measurement corpus:
10 projects, 20,000 issues over parent chains and `blocked_by` links, 40,000 documents with 200,000 versions, 80,000 asks, 370,000 comments, 60,000 messages, and 1,250,000 filler events at `--scale 1`, plus the ask openings and deliveries.
Use `--profile expert-press` for the six expert-route traces at recent production sizes.
It is deterministic: one fixed base time, one fixed random seed, and block ids from a counter each version's render holds, b1, b2, … in document order (`renderVersion`, `pmdoc.ParseWithBlockIDs`), so two runs at one scale write the same rows and a reading taken before a change and one taken after it read the same data.
The text is drawn from a Zipf list of 20,000 words, so the `tsvector` columns carry real lexemes at known frequencies.
An issue is embedded whole, through its own `embeddings` row, and a document, an ask, a comment and a message are [embedded in windows of their blocks](/legion/dispatch/server/search/) (`document_block`, `ask_part`, `comment_block` and `message_block` rows), with no row of their own kind since migrations `20261102233626` to `20261102233629`.
So the seed gives a vector to every other issue in plan order and, for every other document, ask, comment and message in plan order, to its first window by id, which it reads back after writing the windows (`refs.WriteDocumentWindows`, `refs.WriteItemWindows`, `refs.WriteItemsWindows`); an owner with no window gets none.
That is about 285,000 vectors at `--scale 1`, the count the rule before windows gave (a vector for half the rows of each kind), and every window arm of meaning search has rows to read.

The largest project also holds Legion history: observations, plans, runs, titled session events, stored facts and filings.
At `--scale 1`, its admission page covers 2,240 issues, 940,800 observations, 26,880 runs and 1,494 plan nodes.
The initial `issue_facts` values are stand-ins, not facts computed by the consumer.
Before timing an admission move, run an untimed settling pass and preserve its resulting rows as the starting state for each timed pass.

```sh
cd packages/envoy
go run ./cmd/dispatch-seed --database-url <url> [--profile expert-press] [--scale <f>] [--no-migrate]
```

`--database-url` is required.
`--scale` defaults to 1, takes a value from 0.0001 to 1000, and multiplies the selected profile's row counts.
A scale outside that range is refused with exit status 2 before any row is written.
Each count rounds separately and small runs keep the minimum rows needed by their fixture.
Both profiles keep at least three sessions, so the answers read can select distinct old, most-delivered and fewest-delivered sessions.
In the default profile, `--scale 0.01` seeds about 200 issues.
The command migrates the database itself with `(*store.Store).Migrate`, as the other subcommands do, and never by booting a server, whose background loops would write to the data set it is building;
`--no-migrate` skips that step, and with it the search index build and the drop of the indexes this release retires that follow it, for a database somebody else migrated from another commit, which is what a before-and-after measurement across two commits needs.
Seed replies inherit their parent's owner and ask thread.
The writer stores the comment each reply answers when `comments.answers` is present, and can seed the schema before that column with `--no-migrate`.
It refuses a database that already holds a `projects` or an `issues` row, naming what it found:
it writes fixed keys, so a second run over the same rows would fail halfway through.

It calls the server's own indexers over what it writes
— `refs.PlanBlocks` for each document's latest version, `refs.PlanNewItemIndex` and `refs.QueueNewItems` for batches of new comments, `refs.IndexItem` for edited comments and messages, and `refs.PlanAskParts` for each ask's parts (its question, its options and the answer it holds), with the plans run by the seed's own transaction (`store.RunWrite`), since it joins no write phase of the server's
— and then settles the document and delivery state those writes leave owed:
the block index, the item blocks, the task counts, the reference excerpts, the event publication, the record of the `document_search` fill an older build runs and the search table are all already done (the seed drains `search_items_queue` with the worker's own batch, `store.Store.DrainSearchItemsQueue`, where the schema holds that queue), and the per-owner `last_seq` counters match the seeded events, so the first comment, ask, message, upload or title edit written to a seeded issue does not fail the unique `(issue_key, seq)`.
Comment rows, their new block indexes and their windows are written a batch at a time; asks' windows are stamped once per batch of owners.
An edited comment keeps both indexed revisions, including the blocks its edit removed.
On the current schema form, versions are copied newest first, keeping every historical version and its schema version without rewriting the latest document-search row for each older version.
A server's first boot still runs, from their start, the boot passes the seed does not settle, and none of them writes a `document_search` or search table row: among them the text tree fill, the refs forms index and the recount of the coverage counts.
Every ask is written with its `ask.opened` event, in the ask's own transaction as the create route writes it, because every read of an ask resolves that event and fails the whole request when the ask has none, which would answer 500 on the ask lists, the ask read, the Inbox and an issue's `open_asks`.
The ask read resolves it in the ask's own row statement (`events.AskOpenedEventIDSQL`), and the ask lists, the Inbox and `open_asks` resolve it for all their asks in one statement of their batch (`events.QueueOpenedEventIDs`, the statement of `events.OpenedEventIDs`).
Some of the `issue.updated` events of each issue record its status moves, each with the payload that the status write of Dispatch gives that event: the issue with its new `status`, and a `changed` list that names `status`.
The newest move of an issue is into the status that the issue is in now, so the second fault of `GET /api/v1/priorities` and the listing with `?moved=true` read real moves, and the report counts the moves and the moves into `backlog` or `icebox`, which are the rows of `events_backlog_moves`.
An issue in `backlog` or `icebox` is still re-ranked after its newest move: its later updates are `issue.updated` events whose `changed` names `rank` alone, each with the payload that a rank write gives that event, and the newest leaves the issue at the rank its row holds.
So `events_issue_state` holds entries above the move that `events_backlog_moves` does not, and the backlog move's measurement in `TestStatementTimings` reads what that index saves; the report counts the re-ranks.
The other filler events take types the keyword fill passes over (`child.added`, `child.status`, `comment.resolved`, `message.accepted` and `artifact.version.created`), and the seed person's filler messages on a document or a project carry an id of their own, so the keyword fill (`textversions.Run`) reads a seeded log to its newest event rather than stopping at the first payload it cannot read.
It ends with one full `search_term_stats` build for every project, so no measured related-terms pass is a first-use full build, and with `vacuum (analyze)`, not `analyze`:
a freshly loaded table has no all-visible pages, so the planner avoids an index-only scan on it however good the statistics are.
The vacuum takes every relation a database-wide `vacuum (analyze)` takes, four at a time on connections of their own, as `vacuumdb --jobs` does, and updates the database's frozen-xid horizon once after them.
Each connection runs with no statement timeout because `openSeedStore` supplies `statement_timeout=0` as a startup parameter, overriding the 30 s default that migration `20261224031500_role_statement_timeout` gives the role, which would end the vacuum of a large relation.
A partition is left out when one of its ancestors is on the list, since the vacuum of a partitioned table takes each of its partitions.
The largest relations start first, a partitioned table by the size of its partition tree, so no job is left with a large one at the end.
That vacuum needs PostgreSQL 17 or later, for the `MAINTAIN` privilege it lists the relations by.
On an older server, or where the role may maintain a relation in a schema it may not use and so cannot name it, the seed runs one database-wide `vacuum (analyze)` instead.

That build is the one the database's own schema carries, read once from the catalogue rather than by running a build and catching its error, which could not tell a missing column from a real failure:
a database holding `search_term_totals.snapshot` (migration `20261101182515_search_term_totals_snapshot`) is built by the server's own pass (`api.RefreshEverySearchTermStats`, which the command's `buildEverySearchTermStats` calls), so the row carries the snapshot that makes the first measured pass a step pass;
a database migrated from an older commit, which is what `--no-migrate` seeds for the "before" side of a two-commit measurement, is built by that release's four statements, which write `items` and `refreshed_at` alone.
Either way the step fails the command when it built fewer projects than the seed wrote.

The seed also delivers the words of a person to agent sessions, so the agents' answers read (`GET /api/v1/agents/{session_id}/answers`, `sessionanswers.List`) has items to list.
A delivery is an event of one of the five types that this read lists: `ask.answered`, `comment.created`, `message.created`, `message.answered`, and `ask.resolved` for a decline.
The seed's person writes each delivery, on the comment, message or ask that it carries, at the time of that item.
Each payload has the shape that Dispatch's own writer gives an event of that type.
When a delivery answers or declines an ask, the row of the ask holds the same answer or decline.
Its `published_destinations` holds the topic of its owner and then the topics of one to three sessions, in the order that the outbox records them.

Each delivery is already published, so the outbox has no work to do.
The seed writes no `comment_deliveries` or `message_deliveries` row.
At `--scale 1`, about 2,000 deliveries are in the last 72 hours of the seeded year, and they go to 400 sessions.
One more session, the old one, gets 20 of them, and 10,000 more in the 60 days that end a week before the seeded year ends.
The answers window has one rule, `answerswindow.StartQuery` in `internal/dispatch/answerswindow`, which the seed's report, the seed's test and the measurements all read: the window starts 72 hours before the newest `created_at` of a person's event of the five types whose destinations name a session.
The seed dates its rows relative to the fixed `baseTime` and `seedSpan` in [`ids.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch-seed/ids.go), not the time of the run.
A measurement therefore reads that start from the database and binds it as `since`, and never binds `now()` less 72 hours.

The command prints every table's row count;
every figure the sizes are stated as a distribution rather than a count (the issues per project, the parent chain depths, the issues with three or more blockers, the documents with 28 versions, the markdown size bands, the anchored comments and asks, the open asks, the root messages, the events with a session actor, the rows with an embedding by kind, the owners of each window kind that hold an embedded window, and the edges of `graph_edges` by kind);
a rare, a medium and a common word with the number of documents each is in, measured rather than assumed;
and the subjects a measurement binds — the largest project, the heavily linked issue, the deepest parent chain, the document carrying anchored comments and a table-row anchor, the head of the longest mention chain, one of the large documents, the session ids for the agent activity read, the `model` value on every vector and the row whose embedding is the query vector to bind.
It also prints the number of person events of each type that the seed delivered to sessions.
For the answers read, it prints the start of the window and three sessions, each with its deliveries in the window and before it.
The first session is the old one, which has the most deliveries before the window.
Of the other sessions, the second has the most deliveries in the window, and the third has the fewest there, but at least one.
When two sessions have the same count, the session with the lower id is chosen.

Tests that run paired seeds write each seed's progress directly to a separate `dispatch-seed-<test>-seed-<index>-*.log` in Bazel's undeclared outputs.
The heavy Inbox reader test keeps its output there too, while retaining the buffer its assertions read.
These files retain completed phase timings if the test process times out; outside Bazel they go to the system temporary directory, and the test logs their paths.

Measurements are taken with durability on and memory pinned, and every number is recorded beside those settings:
`fsync=on`, `synchronous_commit=on`, `full_page_writes=on`, and a `shared_buffers`, `maintenance_work_mem` and `effective_cache_size` the run names.
A cluster with the write settings off leaves no page all-visible, and a small `shared_buffers` decides a share-of-plan reading on its own.
A full run at `--scale 1` takes about an hour and twenty minutes and leaves a database of about 14 GB.

**What the seeded documents do not carry.**
The seed writes `artifact_versions`, the block index and the reference rows, and it does not build the ygo document state that a version written through the API carries.
Two things follow, and a measurement has to work around both:
an upload over a seeded document (`POST /api/v1/issues/{key}/artifacts` under its name) answers `404`, where an upload over a document the API itself made answers `201`;
and `GET /api/v1/issues/{key}/artifacts/{slug}/text` answers an empty markdown for one, however large its latest version is.
Every statement this tool exists to measure reads the rows and is unaffected.
A write-route measurement therefore creates its own document through the API on the seeded database and writes over that;
the triggers a version insert fires, which is what such a measurement is about, do not depend on who wrote the document's earlier versions.

### Expert press corpus

`--profile expert-press --scale 1` writes 16,371 issues, 110,090 documents, 11,804 asks, 210,709 comments, 34,551 messages, 991,424 source-level `refs`, 1,303,188 document `block_refs`, and 1,671,455 total events.
The seed counts the stored rows and fails if any of these totals differs from its target.
The event total includes every ask opening and the deliveries the seed actually plans; the remaining events are filler.

The profile targets 4.46M current document blocks and 602,385 document versions.
It adds paragraphs after the original tables without renumbering existing paragraph or table-row anchors.
Documents cite 900,000 distinct source-target pairs and repeat 403,188 of those citations in other blocks.
The source-level index counts a target once per document; the block index counts it once per block.
The seed indexes the newest and penultimate versions, plus one more for about 24% of documents, to produce roughly 9.98M rows of block-text history through the actual version indexer.
The report compares stored counts for these tables and for `graph_nodes` and `graph_tuples` against the census estimates (5.85M nodes and 28.4M tuples); those estimates are not equality checks for the graph or text projections.
This profile does not run the separate display-tree fill.

The issue and thread distributions are synthetic, not measured production percentiles.
Standalone issue asks and independently assigned issue comments follow the synthetic distribution `expertPressIssuePicker` defines in `cmd/dispatch-seed/plan.go`, including which issues receive no standalone asks.
An ask in a document block belongs to the document's issue, or to the document itself if it has no issue.
Replies keep the owner of their thread.
Three open asks on the hub have at least 512, 256, and 128 comments at scale 1.
The report lists measured distributions and the issue keys and ask IDs for typical nonempty and busy public reads.
The comment subjects are open issues in public projects with at least one comment.
The ranking counts every row with the issue's key, including ask replies, and breaks ties by issue key.
The hub's spec cites issues in two private projects; the restricted test reader can see the spec and only one of those projects.

Use a fresh, disposable Postgres for a full seed; the default profile's size and runtime measurements above do not apply.
With `--no-migrate`, use a schema that already includes project access.
From the repository root, run the reduced profile test against a private test Postgres:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -count=1 -run '^TestExpertPressSeedProfile$' ./packages/envoy/cmd/dispatch-seed
```

To trace the six API cases, make a fresh writable clone named `dispatch_press_trace` from the completed seed on a private PostgreSQL server listening on `127.0.0.1:5433`.
Do not use the seed database itself or the API suite's test database.
From the repository root, run:

```sh
DISPATCH_EXPERT_PRESS_DATABASE_URL='postgres://legion_test@127.0.0.1:5433/dispatch_press_trace?sslmode=disable' \
DISPATCH_EXPERT_PRESS_SCALE=1 \
go test -v -count=1 -run '^TestExpertPressRoutesOnSeededCorpus$' ./packages/envoy/internal/dispatch/api
```

Use `DISPATCH_EXPERT_PRESS_SCALE=0.001` for a clone of the reduced seed.
The test skips when the URL is unset, and refuses other URLs, connection fallbacks, extra PostgreSQL startup parameters, pending migrations, and a census that does not match the selected scale.
It does not migrate, truncate, seed, or drop a database.
It does create test login state, answer two seeded asks, post two comments, and store a Send and its first delivery attempt, so discard the clone after the run, including after a failure.
Use a fresh clone for each run; do not run this test concurrently against one clone.
Run the trace by itself when measuring latency so other tests do not compete for CPU and PostgreSQL resources.

The test uses the lower median nonempty and busiest public, open subjects, counting every row the unpaged comment and ask reads return.
It runs the reads before the writes, with display trees on cookie requests, and traces one Send to a seeded session through a fake listener.
The log gives the route start in UTC and PostgreSQL backend PIDs to match against separately captured server timings.
The SQL timings in the test are client spans; batch statement markers are cumulative within the batch.
The listener's first-byte marks are for its fake registry GET and send POST, not agent receipt.
The first-attempt span uses the pending lookup and settlement commit where those SQL markers are present.
The census and subject selection read the clone before measurement, so this is not a cold PostgreSQL cache or production latency check.

By default, the log records only the byte count and SHA-256 of each successful response body.
An unexpected status can print the first 512 response bytes even when raw capture is disabled.
To keep the raw bytes for comparison, set `DISPATCH_EXPERT_PRESS_RESPONSE_DIR` to an existing private output directory outside the repository, such as one under `$TMPDIR`.
The test logs the files it writes in a new subdirectory there; delete them when the comparison is complete.

Run the statement-count regression test separately on a small fixture; it does not need a seeded clone:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -count=1 -run '^TestExpertPressStatementCounts$' ./packages/envoy/internal/dispatch/api
```

Each of the nine route subtests checks an exact SQL statement count, every statement of a batch included, and an exact round-trip count, a batch counting once.
The fixture has multiple comments, ask replies, and ask followers so that a query per row changes the count.
These counts set no timing bound.

Check the same nine response bodies against the bytes the server answered at the head the baseline names for each:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -count=1 -run '^TestExpertPressAnswerBytesMatchBaseline$' ./packages/envoy/internal/dispatch/api
```

For the negative control, add `-args -expert-press-drop-claimant`.
The browser ask read must fail the byte comparison because the control removes its `claimant` field.

