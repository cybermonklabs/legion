# ClickHouse recordings

From `packages/activity`, run `bun test server/sources/recorded-sql.test.ts` without a store credential.
The test replays the newline-delimited JSON responses in `recorded-sql.json` through the Activity source reader, both writer refresh paths, and the Timeline handlers.
The recording covers modern-only and configured experiment membership queries and the interval revision query with explicit host/session pairs.
Each key is the SHA-256 fingerprint of the emitted SQL and the sorted list of bound parameter names and values, including unused parameters sent by the reader.
Only the multipart transport's CRLF line endings are decoded back to LF; there is no SQL or parameter fallback.
Timeline's named-session refresh records its Dispatch author-mask probe, event reads, and merge receipt reads against the same inline rows.
The diagnostic comment on each named-session statement stays in its replay key.
An isolated read finds the repository of a closed delivery and excludes an opened delivery.
The title fixture records normalized, deduplicated issue keys, including a lowercase key with an internal hyphen.
The authorization read keeps visible title mentions, and the receipt reports Dispatch credit separately.
Another read sees only the invalidation before the observation and sees the exact-cut and later invalidations once the observation advances.
The issue-tree key and project-witness reads both exclude issues filed exactly at the cut.
One millisecond later, both new keys enter the results, and the lower key replaces the earlier witness in its project.

Run `ACTIVITY_CLICKHOUSE_LOCAL=<path of a clickhouse binary> bun server/sources/sql-controls.ts` to execute the same workload on `clickhouse local`, with no store.
Set `ACTIVITY_RECORD_SYNTHETIC_SQL=1` on that command to replace the recordings after all assertions pass.
Record only this way: without `ACTIVITY_CLICKHOUSE_LOCAL`, the command runs through `tq`, which reaches a store.
The recorder accepts only the emitted Activity queries and replaces their table references with checked-in inline synthetic rows before execution.
It refuses unknown relations, table functions, and SQL outside its supported fixture forms; it does not capture a production request or production rows.

For `events.issue_sessions FINAL`, the adapter picks the highest version for each `(issue_key, host, session_id)` before the emitted query filters tombstones or applies the window.
The live workload checks that the inline input contains both obsolete/live revisions and a live row followed by a tombstone, then checks the published winner and the deleted row's absence.
Timeline counts one malformed issue key and one hostless claim in its issue-links coverage receipt. Neither becomes an issue membership; the hostless claim publishes no activity despite a committed fixture message.

One session has an older committed batch and a newer batch that the latest classifier result already covers.
The emitted certification query rejects that result one millisecond before the new commit and exactly at it, then accepts it one millisecond after it.
Before the commit, Timeline reports unknown work for that session. Afterward, even while its host is pending, Timeline counts 892 ms of stalled time and 92 ms outside the classifier.
A window past the same host's import cutoff keeps that subtotal and reports partial coverage. A second session whose classifier result does not cover the newly visible batch still contributes no state time.
With unproved membership, Timeline keeps the scoped rows and reports null for the session totals and role counts.
After adding a membership proof to that fixture generation, the summary reports one session under `DEMO-2`, one under `DEMO-6`, two for project `DEMO`, and two across all projects.
`DEMO-6`'s link has a stored end before the window, and its session's transcript overlaps the window, so the session counts.
A second `DEMO-6` link, `late-batch`, has the same stored span, but its transcript is in a batch loaded after every observation of the workload, so the source does not read it.
The inline `system.columns` has no `claim_periods`, as the store does not yet, so the workload reads memberships without claim periods.
A separate control reads a root claim row in that change's shape on ClickHouse: the session's span in `started_at` and `ended_at`, and two claims, one still open, in `claim_periods`.

The source read certifies a session with an observed block-zero load. Separate sessions fail certification when their only load is exactly at the observation, their result belongs to an old classifier epoch, their result predates an invalidation, or their newest result refuses classification.
An invalidation exactly at the observation is not visible either; a result that covers it can certify one millisecond later, but a stale result cannot.
An older visible load cannot substitute for a missing commit record on another batch of the same session.
A separate control runs the classifier change read on ClickHouse against its own inline loads, invalidations, cuts and classifier runs: it names a batch loaded in the visibility margin or after the previous observation, a loading batch, a later invalidation, the newest kept-or-older run whose cut predates the cut in effect at the margin's bound, and every later run, each with its run unless a batch names the session too; it leaves out older loads, invalidations and runs, and answers null after a new classifier epoch or when no kept-or-older run is that old.

The modern experiment has no issue membership. Its path identifies one `runner` session even though its title is blank.
That session has activity in two buckets. Timeline reports partial work because a later batch can affect the retained classifier result.
The configured legacy source recovers the case-preserving trial name `Trial-Case` from its working directory, not its title.
Both transcripts open in their own scopes. Requests with the other source's host return 404 without reading the transcript store.

The published experiment table has three members before legacy configuration and five after configuration and the next observation.
The first generation has the modern `runner` and two lower-bound members: one ends at `from`, and one starts at `from` without an end.
The next generation adds the legacy trial and a modern session whose batch committed between observations.
One millisecond after the second observation, a newly committed member appears, and an existing member disappears when its replacement path no longer qualifies.
An older committed row supplies the modern `runner`'s membership metadata.
Its span uses the newest row clipped to the cut and is approximate because a later committed touch names a different batch.
One millisecond after the replacement commits, the reader returns its new experiment and title and no longer reports the old closed span.
The source excludes a session that starts at `to`, rows with no time evidence at or after `from`, and a candidate in an uncommitted batch.

The fixture rejects a loose `linux-experiments/trials` path, an uppercase modern identifier, and a `notes` path.
It also rejects a valid modern path on the legacy host and a valid legacy working directory on the modern host.
The legacy source rejects the container name `trials`, a nested path, and a sibling of the configured root.
The membership receipt names the modern host. It names the legacy host only when configured, and otherwise says the legacy source is unavailable.

The metadata control checks whole and named issue links with a post-cut title and folder, and checks that Timeline skills label older committed metadata or refuse when a committed row is absent.
The inline fixtures exercise the queries against synthetic rows.
The query tests below exercise physical merges.

## Experiment membership

`experiment-sql.json` holds ClickHouse's answers for `server/sources/experiments.test.ts`, recorded over that test's inline transcript rows; `bun test server/sources/experiments.test.ts` replays them.
`ACTIVITY_RECORD_SYNTHETIC_SQL=1 bun test server/sources/experiments.test.ts` with a signed-in `tq` runs the same reads on ClickHouse and replaces the recordings.

## What a read reads

`query-reads.json` holds ClickHouse's answers, with the rows and bytes it read, for the reads `server/sources/queries.test.ts` measures; `bun test server/sources/queries.test.ts` replays them.
The test runs the production SQL over MergeTree tables with the store's sort keys and one row to a granule.
The cost fixtures leave versions unmerged.
The session fixtures also force replacement and partial merges with `OPTIMIZE TABLE ... FINAL`.
It checks each claim about cost as a difference between two fixtures that differ only in rows the read must skip or must read once.
`ACTIVITY_CLICKHOUSE=<path of a clickhouse binary> ACTIVITY_RECORD_SYNTHETIC_SQL=1 bun test --timeout 120000 server/sources/queries.test.ts` runs the same SQL on `clickhouse local` and replaces the recordings after all assertions pass; without `ACTIVITY_RECORD_SYNTHETIC_SQL=1` it runs on ClickHouse and writes nothing.
It reads no store.

# Envoy calls in eval cells

`eval-envoy-corpus.json` is the table of omp `eval` cells that `eval-envoy.test.ts` reads: one row per cell, with its declared answer under the grammar of `eval-envoy.ts` (a call, no call, or the rule that refuses it), and what CPython 3.11, 3.12, 3.13 and 3.14 did with it.
The test checks the reader's answer against the declared one, checks that every call the reader reads is the call CPython ran, and checks the reader's strings and comments against CPython's tokens.

`eval-envoy-oracle.py` writes and checks the file. From `packages/activity`, run `uv run --no-project --python 3.1x python -I server/sources/testdata/eval-envoy-oracle.py write` once under each of 3.11 to 3.14, then `check` under each.
`write` regenerates the rows from the oracle's declared tables and records, for the running version, each Python cell's run in a fresh child (the Envoy call it made, the tools it called, and the exception it raised) and CPython's string and comment tokens; it refuses to write when a declared answer is false against a run.
`check` first compares the file's rows with the declared rows, and exits 1 before any cell runs when they differ; it then runs a control cell and a planted fault, recomputes the running version's fields from the declared cells, compares them with the file, and prints its counters; it exits 1 on a difference, 2 when the control or the fault fails, and 3 when a counter is 0.
The answers come from the declared tables and the runs from CPython, never from the reader. To add a counterexample, add a row to a declared table, run `write` under each version, and run `bun test server/sources/eval-envoy.test.ts`.
