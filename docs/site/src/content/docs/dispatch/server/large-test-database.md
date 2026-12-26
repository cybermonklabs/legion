---
title: A large test database
---
## A large test database

Use `--profile expert-press` for the expert press corpus below.

The initial `issue_facts` values are stand-ins, not facts computed by the consumer.
Before timing an admission move, run an untimed settling pass and preserve its resulting rows as the starting state for each timed pass.

```sh
cd packages/envoy
go run ./cmd/dispatch-seed --database-url <url> [--profile expert-press] [--scale <f>] [--no-migrate]
```

The seed disables `statement_timeout` on its connections because it loads a database it alone writes and its statements grow with `--scale`.

It ends with one full `search_term_stats` build for every project, so no measured related-terms pass is a first-use full build, and with `vacuum (analyze)`, not `analyze`.
`VACUUM` marks eligible heap pages all-visible, and the `ANALYZE` step collects planner statistics.
`ANALYZE` alone does not set those visibility-map bits; without them, an index-only scan must visit heap pages and can cost more.

The seed dates its rows relative to the fixed `baseTime` and `seedSpan` in [`ids.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch-seed/ids.go), not the time of the run.
A measurement therefore reads the start of the answers window from the database and binds it as `since`, and never binds `now()` less 72 hours.

The seed prints the subjects a measurement binds (`reportSubjects`), such as the largest project and the row whose embedding is the query vector: this run's plan and draw decide them, so a measurement reads them from the report, not from the code.

Measurements are taken with durability on and memory pinned, and every number is recorded beside those settings:
`fsync=on`, `synchronous_commit=on`, `full_page_writes=on`, and a `shared_buffers`, `maintenance_work_mem` and `effective_cache_size` the run names.
On a cluster with `synchronous_commit` off, the seed's closing `vacuum (analyze)` can leave a permanent table's pages unmarked while a row's commit WAL is unflushed and the page's log sequence number (LSN) is below the commit's LSN.
In that case, PostgreSQL cannot yet set the row's committed hint.
`VACUUM` requires committed hints and visibility to all transactions before marking a page all-visible.
A small `shared_buffers` decides a share-of-plan reading on its own.
A full run at `--scale 1` takes about an hour and twenty minutes and leaves a database of about 14 GB.

**What the seeded documents do not carry.**
The seed writes `artifact_versions`, the block index and the reference rows, and it does not build the ygo document state that a version written through the API carries.
Two things follow, and a measurement has to work around both:
`GET /api/v1/issues/{key}/artifacts/{slug}/text` answers an empty markdown and no token for a seeded document, however large its latest version is;
and the first upload over one (`POST /api/v1/issues/{key}/artifacts` under its name, with no precondition) gives its blocks new ids and so rewrites each of its mention rows, which no version of a production document does.
A write-route measurement therefore creates its own document through the API on the seeded database and writes over that;
the triggers a version insert fires, which is what such a measurement is about, do not depend on who wrote the document's earlier versions.

### Expert press corpus

The issue and thread distributions are synthetic, not measured production percentiles.

Use a fresh, disposable Postgres for a full seed; the default profile's size and runtime measurements above do not apply.
With `--no-migrate`, use a schema that already includes project access.
From the repository root, run the reduced profile test against a private test Postgres:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -count=1 -run '^TestExpertPressSeedProfile$' ./packages/envoy/cmd/dispatch-seed
```

Run the statement-count regression test separately on a small fixture; it does not need a seeded clone:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -count=1 -run '^TestExpertPressStatementCounts$' ./packages/envoy/internal/dispatch/api
```

Check the response bodies of the same requests against the bytes the server answered at the head the baseline names for each:

```sh
DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:?Set a test PostgreSQL URL}" \
go test -count=1 -run '^TestExpertPressAnswerBytesMatchBaseline$' ./packages/envoy/internal/dispatch/api
```

For the negative control, add `-args -expert-press-drop-claimant`.
The browser ask read must fail the byte comparison because the control removes its `claimant` field.

