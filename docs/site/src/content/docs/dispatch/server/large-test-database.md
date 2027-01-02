---
title: A large test database
---
## A large test database

Use an empty, disposable database for the seed: it writes fixed keys, so it refuses a database that already holds a project or an issue.
Do not start a server to migrate the measurement database: its text tree fill can end on the empty database and pass over the seeded rows.
For comparisons across commits, migrate with the build being measured and pass `--no-migrate` to the seed, which needs the schema of its own build or of a later one and refuses an older one.
Fill both databases with the seed of the older of the two builds.
Keep the profile, the scale and the seed's build the same for before-and-after measurements: the fixed random seed and base time make the generated corpus comparable.
A post of an issue thread is an issue comment, a root or a reply in its root's thread, so the seed writes no message.
The seed's Legion counts follow production's for each issue that Legion worked, so that the largest project's admission page at `--scale 1` is at least as large as production INFRA's was.

```sh
cd packages/envoy
go run ./cmd/dispatch-seed --database-url <url> [--application-name <name>] [--profile expert-press] [--scale <f>] [--no-migrate] \
  [--answered-questions <n> --answered-in-largest <n>] [--embedder-identity <identity>]
```

`--answered-questions` and `--answered-in-largest` set how many answered questions the default profile holds, in all and in its largest project.
The seed adds the questions that its scale lacks, and refuses a number below what that scale answers by itself.
`--embedder-identity` gives every row of `embeddings` a vector and marks it as that embedder's, such as `azure:<endpoint host>/<deployment>`.
Without it, about half of the rows have a vector, all under a name that no embedder has.
With it, the seed also pauses the fill of the meaning vectors, which would otherwise run beside the measurement.

One full run of the default profile at `--scale 1` took about 80 minutes and left a database of about 14 GB, so size the disk before you start.
No full run of the larger `expert-press` profile was measured, so allow more time and disk for it.
The seed attaches the meaning-vector partitions after it creates the projects and before it writes vectors, so that the seeded rows need no attach-time repairs; an attach that fails is only logged.
The seed disables `statement_timeout` on its connections, after their settings expand, because it loads a database it alone writes and its statements grow with `--scale`; the term statistics and the keyword fill still set bounds of their own.
`--application-name` optionally selects the root PostgreSQL application name after the executable expands the supplied DSN, service and inherited environment.
The name option leaves the DSN and opaque `options` unchanged; later intentionally named connections, including the seed's vacuum connection, keep their own names.
Omit the flag to preserve the supplied root name; `--application-name=` explicitly clears it.
An explicitly supplied flag, including an empty one, cannot be used with `--stored-questions`.

After the seed, run `envoy-dispatch migrate`, or start a server with the migrate step off, before timing requests through a server.
The seed settles only part of the indexing that its writes leave owed, and a server that rewrites the other rows during a run would make the two sides of a comparison read different data.
A serving process with the `worker` role still runs passes over the seeded rows, among them the text tree fill (unless `DISPATCH_TEXT_TREE_FILL=off`), the references forms index, the recount of the coverage counts and the activation of the search upkeep (it has ended once `select activated_at from search_upkeep_state` answers a time), so let them finish before timing too, and run it without a working embedder, which would drop the seeded vectors.
A server may run with an embedder on a database seeded with `--embedder-identity`, if that identity is the embedder's own: it then keeps the vectors and finds none to make.
The text tree fill stores no tree for the seeded texts, because the seed dates its rows in 2025 and the fill takes only texts created in the last 30 days.
So the first read of a seeded text also parses it: before you time a read, make the same read once untimed.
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

Take no row count and no size from a database on which you timed writes, because their rows are still there.
Restore the database first, or compare the count with one from a copy on which nobody timed writes.

Give a time from disk as the number of pages that came from the disk and the time for each, because the total alone says nothing of another disk or another size.
Empty the machine's file cache before the reading as well as PostgreSQL's shared buffers: PostgreSQL counts a page from that cache as read.
Where a statement needs tens of thousands of scattered rows, read in its plan whether it fetches them by one index lookup after another or by a bitmap, because `= any(array(...))` in the SQL does not decide that.

**What the seeded documents do not carry.**
A seeded document has version rows without ygo state, so `GET /api/v1/issues/{key}/artifacts/{slug}/text` answers an empty markdown and no token for it.
For write measurements of a document, create one through the API and overwrite it; the version-insert triggers do not depend on who wrote earlier versions.

### Expert press corpus

The profile's block and version counts come from a production census; its issue and thread distributions are synthetic, not measured production percentiles.

From the repository root, run the reduced profile test against a private test Postgres:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -tags testhooks -count=1 -run '^TestExpertPressSeedProfile$' ./packages/envoy/cmd/dispatch-seed
```

Run the statement-count regression test on a small fixture.
Keep several comments, ask replies and ask followers in that fixture, so that a query for each row changes the count:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test $(packages/envoy/scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^TestExpertPressStatementCounts$' ./packages/envoy/internal/dispatch/api
```

Check the response bodies of the same requests, except the four Inbox reads and the `send-at-commit` form of the Send, against the bytes the server answered at the head the baseline names for each:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test $(packages/envoy/scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^TestExpertPressAnswerBytesMatchBaseline$' ./packages/envoy/internal/dispatch/api
```

To refresh the baseline after a change that moves an answer on purpose, run the check from `packages/envoy/internal/dispatch/api` with `-args -expert-press-update <head>`: it rewrites in `testdata/expert_press_baseline.json` only the cases whose bytes differ, recording `<head>` for each, and its diff is what to read before keeping it.

For the negative control, add `-args -expert-press-drop-claimant`.
The browser ask read must fail the byte comparison because the control removes its `claimant` field.

