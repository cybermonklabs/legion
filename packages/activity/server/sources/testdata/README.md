# ClickHouse recordings

From `packages/activity`, run `bun test server/sources/recorded-sql.test.ts` without a store credential.
The test replays the newline-delimited JSON responses in `recorded-sql.json` through the Activity source reader, both writer refresh paths, and the Timeline handlers.
The recording covers modern-only and configured experiment membership queries and the interval revision query with explicit host/session pairs.
Each key is the SHA-256 fingerprint of the emitted SQL and the sorted list of bound parameter names and values, including unused parameters sent by the reader.
Only the multipart transport's CRLF line endings are decoded back to LF; there is no SQL or parameter fallback.

Run `bun server/sources/sql-controls.ts` with a configured `tq` to execute the same workload on ClickHouse.
Set `ACTIVITY_RECORD_SYNTHETIC_SQL=1` on that command to replace the recordings after all assertions pass.
The recorder accepts only the emitted Activity queries and replaces their table references with checked-in inline synthetic rows before execution.
It refuses unknown relations, table functions, and SQL outside its supported fixture forms; it does not capture a production request or production rows.

For `events.issue_sessions FINAL`, the adapter picks the highest version for each `(issue_key, host, session_id)` before the emitted query filters tombstones or applies the window.
The live workload checks that the inline input contains both obsolete/live revisions and a live row followed by a tombstone, then checks the published winner and the deleted row's absence.
Timeline counts one malformed issue key and one hostless claim in its issue-links coverage receipt. Neither becomes an issue membership; the hostless claim publishes no activity despite a committed fixture message.

One session has an older committed batch and a newer batch that the latest classifier result already covers.
The emitted certification query rejects that result one millisecond before the new commit and exactly at it, then accepts it one millisecond after it.
Before the commit, Timeline reports unknown work for that session. Afterward, even while its host is pending, Timeline counts 892 ms of stalled time and 92 ms outside the classifier.
A window past the same host's import cutoff keeps that subtotal and reports partial coverage. A second session whose classifier result does not cover the newly visible batch still contributes no state time.
The Timeline summary reports one session with an observed span under `DEMO-2`, one under `DEMO-6`, two for project `DEMO`, and two across all projects.
`DEMO-6`'s link has a stored end before the window, and its session's transcript overlaps the window, so the session counts.
A second `DEMO-6` link, `late-batch`, has the same stored span, but its transcript is in a batch loaded after every observation of the workload, so the source does not read it.
The inline `system.columns` has no `claim_periods`, as the store does not yet, so the workload reads memberships without claim periods.
A separate control reads a root claim row in that change's shape on ClickHouse: the session's span in `started_at` and `ended_at`, and two claims, one still open, in `claim_periods`.

The source read certifies a session with an observed block-zero load. Separate sessions fail certification when their only load is exactly at the observation, their result belongs to an old classifier epoch, their result predates an invalidation, or their newest result refuses classification.
An invalidation exactly at the observation is not visible either; a result that covers it can certify one millisecond later, but a stale result cannot.
An older visible load cannot substitute for a missing commit record on another batch of the same session.

The modern experiment has no issue membership. Its path identifies one `runner` session even though its title is blank.
That session has activity in two buckets. Timeline reports partial work because a later batch can affect the retained classifier result.
The configured legacy source recovers the case-preserving trial name `Trial-Case` from its working directory, not its title.
Both transcripts open in their own scopes. Requests with the other source's host return 404 without reading the transcript store.

The published experiment table has three members before legacy configuration and five after configuration and the next observation.
The first generation has the modern `runner` and two lower-bound members: one ends at `from`, and one starts at `from` without an end.
The next generation adds the legacy trial and a modern session whose batch committed between observations.
One millisecond after the second observation, a newly committed member appears, and an existing member disappears when its replacement path no longer qualifies.
An older committed row still supplies the modern `runner` and its closed transcript span while newer rows are not visible.
One millisecond after the replacement commits, the reader returns its new experiment and title and no longer reports the old closed span. A later uncommitted row does not win either read.
The source excludes a session that starts at `to`, rows with no time evidence at or after `from`, and a candidate in an uncommitted batch.

The fixture rejects a loose `linux-experiments/trials` path, an uppercase modern identifier, and a `notes` path.
It also rejects a valid modern path on the legacy host and a valid legacy working directory on the modern host.
The legacy source rejects the container name `trials`, a nested path, and a sibling of the configured root.
The membership receipt names the modern host. It names the legacy host only when configured, and otherwise says the legacy source is unavailable.

Neither replay nor the live workload tests production counts, parent agreement, or the physical `FINAL` behavior of MergeTree tables.

# Envoy calls in eval cells

`eval-envoy-corpus.json` is the table of omp `eval` cells that `eval-envoy.test.ts` reads: one row per cell, with its declared answer under the grammar of `eval-envoy.ts` (a call, no call, or the rule that refuses it), and what CPython 3.11, 3.12, 3.13 and 3.14 did with it.
The test checks the reader's answer against the declared one, checks that every call the reader reads is the call CPython ran, and checks the reader's strings and comments against CPython's tokens.

`eval-envoy-oracle.py` writes and checks the file. From `packages/activity`, run `uv run --no-project --python 3.1x python -I server/sources/testdata/eval-envoy-oracle.py write` once under each of 3.11 to 3.14, then `check` under each.
`write` regenerates the rows from the oracle's declared tables and records, for the running version, each Python cell's run in a fresh child (the Envoy call it made, the tools it called, and the exception it raised) and CPython's string and comment tokens; it refuses to write when a declared answer is false against a run.
`check` first compares the file's rows with the declared rows, and exits 1 before any cell runs when they differ; it then runs a control cell and a planted fault, recomputes the running version's fields from the declared cells, compares them with the file, and prints its counters; it exits 1 on a difference, 2 when the control or the fault fails, and 3 when a counter is 0.
The answers come from the declared tables and the runs from CPython, never from the reader. To add a counterexample, add a row to a declared table, run `write` under each version, and run `bun test server/sources/eval-envoy.test.ts`.
