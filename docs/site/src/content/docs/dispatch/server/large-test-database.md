---
title: A large test database
---
## A large test database

Use an empty, disposable database for the seed: it writes fixed keys, so it refuses a database that already holds a project or an issue.
Do not start a server to migrate the measurement database: its text tree fill can end on the empty database and pass over the seeded rows.
For comparisons across commits, migrate with the build being measured and pass `--no-migrate` to the seed, which needs a schema of migration `20261224033128` or later, or fails partway.
Keep the profile, the scale and the seed's build the same for before-and-after measurements: the fixed random seed and base time make the generated corpus comparable.
Before timing an admission move, run an untimed settling pass and preserve its resulting rows as the starting state for each timed pass, because the seeded `issue_facts` are stand-ins rather than the consumer's computed facts.
The seed's Legion counts follow production's for each issue that Legion worked, so that the largest project's admission page at `--scale 1` is at least as large as production INFRA's was.

```sh
cd packages/envoy
go run ./cmd/dispatch-seed --database-url <url> [--profile expert-press] [--scale <f>] [--no-migrate]
```

<<<<<<< base
One full run of the default profile at `--scale 1` took about 80 minutes and left a database of about 14 GB, so size the disk before you start.
No full run of the larger `expert-press` profile was measured, so allow more time and disk for it.
The seed attaches the meaning-vector partitions after it creates the projects and before it writes vectors, so that the seeded rows need no attach-time repairs; an attach that fails is only logged.
The seed disables `statement_timeout` on its connections because it loads a database it alone writes and its statements grow with `--scale`; the term statistics and the keyword fill still set bounds of their own.

After the seed, run `envoy-dispatch migrate`, or start a server with the migrate step off, before timing requests through a server.
The seed settles only part of the indexing that its writes leave owed, and a server that rewrites the other rows during a run would make the two sides of a comparison read different data.
A serving process with the `worker` role still runs passes over the seeded rows, among them the text tree fill (unless `DISPATCH_TEXT_TREE_FILL=off`), the references forms index and the recount of the coverage counts, so let them finish before timing too, and run it without a working embedder, which would drop the seeded vectors.
Keep the seed's block asks out of issue specs, so that the decisions step finds nothing to restore and a `worker` process's `/healthz` answers `decisions_step_owed` 0 once the step has counted.
An ask needs an `ask.opened`, `ask.answered`, `ask.resolved` or `ask.edited` event beside its row, or most reads of it fail.
The seed builds `search_term_stats` before measurements so a related-terms measurement does not pay for a first-use full build.
It finishes with `vacuum (analyze)`: `ANALYZE` alone collects statistics but does not mark heap pages all-visible, so an index-only scan can still need heap reads.
Choose the term-statistics build from the schema catalogue, not by catching a failed build: a missing column and a genuine build failure need different actions.

The seeded year is fixed, not relative to the run.
Read `answerswindow.StartQuery` from the seeded database and bind its answer as `since`; `now()` less the window length measures the wrong year.

The seed prints subjects that a measurement can bind (`reportSubjects`), such as the largest project and the row whose embedding is the query vector: read them from the report or the database, not from the code.

`seedOutputFile` gives a test a file in Bazel's undeclared outputs for its seed's progress, beside any buffer that the test reads, so that the timings of completed phases remain when the test process times out.

Measure with durability on and memory pinned, and record these settings beside each measurement: `fsync=on`, `synchronous_commit=on`, `full_page_writes=on`, `shared_buffers`, `maintenance_work_mem` and `effective_cache_size`; a small `shared_buffers` can decide a share-of-plan reading on its own.
With asynchronous commits, the closing vacuum can run before commit WAL is flushed and leave pages without all-visible bits, which changes index-only-scan costs.
||||||| f6f9f244
`--database-url` is required.
`--scale` defaults to 1, takes a value from 0.0001 to 1000, and multiplies the selected profile's row counts.
A scale outside that range is refused with exit status 2 before any row is written.
Each count rounds separately and small runs keep the minimum rows needed by their fixture.
In the default profile, `--scale 0.01` seeds about 200 issues.
The command migrates the database itself with `(*store.Store).Migrate`, as the other subcommands do, and never by booting a server, whose background loops would write to the data set it is building;
`--no-migrate` skips that step, and with it the search index build and the drop of the indexes this release retires that follow it, for a database somebody else migrated from another commit, which is what a before-and-after measurement across two commits needs.
Seed replies inherit their parent's owner and ask thread.
The writer stores the comment each reply answers when `comments.answers` is present, and can seed the schema before that column with `--no-migrate`.
It refuses a database that already holds a `projects` or an `issues` row, naming what it found:
it writes fixed keys, so a second run over the same rows would fail halfway through.

It calls the server's own indexers over what it writes
— `refs.PlanBlocks` for each document's latest version, `refs.IndexItem` for each comment's and message's blocks, `refs.PlanAskParts` for each ask's parts (its question, its options and the answer it holds), the two plans run by the seed's own transaction as a batch of their own (`store.RunWrite`), since it joins no write phase of the server's
— and then settles the document and delivery state those writes leave owed:
the block index, the item blocks, the task counts, the reference excerpts, the event publication and the search table are all already done (the seed drains `search_items_queue` with the batch the worker runs, `store.DrainSearchItemsQueueIn`, where the schema holds that queue), and the per-owner `last_seq` counters match the seeded events, so the first comment, ask, message, upload or title edit written to a seeded issue does not fail the unique `(issue_key, seq)`.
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
=======
`--database-url` is required.
`--scale` defaults to 1, takes a value from 0.0001 to 1000, and multiplies the selected profile's row counts.
A scale outside that range is refused with exit status 2 before any row is written.
Each count rounds separately and small runs keep the minimum rows needed by their fixture.
In the default profile, `--scale 0.01` seeds about 200 issues.
The command migrates the database itself with `(*store.Store).Migrate`, as the other subcommands do, and never by booting a server, whose background loops would write to the data set it is building;
`--no-migrate` skips that step, and with it the search index build and the drop of the indexes this release retires that follow it, for a database that another commit migrated.
That schema must have the functions that saving a document calls.
The schema of an earlier release lacks them, and the command refuses it with exit status 1 before any row is written.
So in a before-and-after measurement across two commits, fill the "before" database with the `dispatch-seed` of the commit that migrated it.
Seed replies inherit their parent's owner and ask thread.
The writer stores the comment that each reply answers.
It refuses a database that already holds a `projects` or an `issues` row, naming what it found:
it writes fixed keys, so a second run over the same rows would fail halfway through.

It calls the server's own indexers over what it writes
— `refs.PlanBlocks` for each document's latest version, `refs.IndexItem` for each comment's and message's blocks, `refs.PlanAskParts` for each ask's parts (its question, its options and the answer it holds), the two plans run by the seed's own transaction as a batch of their own (`store.RunWrite`), since it joins no write phase of the server's
— and then settles the document and delivery state those writes leave owed:
the block index, the item blocks, the task counts, the reference excerpts, the event publication and the search table are all already done (the seed drains `search_items_queue` with the batch the worker runs, `store.DrainSearchItemsQueueIn`, where the schema holds that queue), and the per-owner `last_seq` counters match the seeded events, so the first comment, ask, message, upload or title edit written to a seeded issue does not fail the unique `(issue_key, seq)`.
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

That build is the server's own pass (`api.RefreshEverySearchTermStats`), so each project's totals carry the snapshot that makes the first measured pass a step pass.
The step fails the command when it built fewer projects than the seed wrote.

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
>>>>>>> source

**What the seeded documents do not carry.**
A seeded document has version rows without ygo state, so `GET /api/v1/issues/{key}/artifacts/{slug}/text` answers an empty markdown and no token for it.
For write measurements of a document, create one through the API and overwrite it; the version-insert triggers do not depend on who wrote earlier versions.

### Expert press corpus

<<<<<<< base
The profile's block and version counts come from a production census; its issue and thread distributions are synthetic, not measured production percentiles.

With `--no-migrate`, use a schema that already includes project access.
||||||| f6f9f244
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
=======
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
With `--no-migrate`, use a schema that this release has migrated.
>>>>>>> source
From the repository root, run the reduced profile test against a private test Postgres:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -count=1 -run '^TestExpertPressSeedProfile$' ./packages/envoy/cmd/dispatch-seed
```

Run the statement-count regression test on a small fixture.
Keep several comments, ask replies and ask followers in that fixture, so that a query for each row changes the count:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -count=1 -run '^TestExpertPressStatementCounts$' ./packages/envoy/internal/dispatch/api
```

Check the response bodies of the same requests, except the four Inbox reads and the `send-at-commit` form of the Send, against the bytes the server answered at the head the baseline names for each:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -count=1 -run '^TestExpertPressAnswerBytesMatchBaseline$' ./packages/envoy/internal/dispatch/api
```

For the negative control, add `-args -expert-press-drop-claimant`.
The browser ask read must fail the byte comparison because the control removes its `claimant` field.

