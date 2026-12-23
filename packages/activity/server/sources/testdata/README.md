# ClickHouse recordings

From `packages/activity`, run `bun test server/sources/recorded-sql.test.ts` without a store credential.
The test replays the newline-delimited JSON responses in `recorded-sql.json` through the Activity source reader, both writer refresh paths, and the Timeline and Overview handlers.
Each key is the SHA-256 fingerprint of the emitted SQL and the sorted list of bound parameter names and values, including unused parameters sent by the reader.
Only the multipart transport's CRLF line endings are decoded back to LF; there is no SQL or parameter fallback.

Run `bun server/sources/sql-controls.ts` with a configured `tq` to execute the same workload on ClickHouse.
Set `ACTIVITY_RECORD_SYNTHETIC_SQL=1` on that command to replace the recordings after all assertions pass.
The recorder accepts only the emitted Activity queries and replaces their table references with checked-in inline synthetic rows before execution.
It refuses unknown relations, table functions, and SQL outside its supported fixture forms; it does not capture a production request or production rows.

For `events.issue_sessions FINAL`, the adapter picks the highest version for each `(issue_key, host, session_id)` before the emitted query filters tombstones or applies the window.
The live workload checks that the inline input contains both obsolete/live revisions and a live row followed by a tombstone, then checks the published winner and the deleted row's absence.
The same workload checks that a malformed membership key is excluded from Timeline and counted in its issue-links coverage receipt.

The session certification control keeps a host pending while counting one session whose latest classifier result covers its loads and invalidation in the active epoch.
A second session on the same host has a newer load than its classifier result covers; it counts as partial and contributes no state time.
The certified session contributes 892 ms of stalled time and 92 ms outside the classifier; the stale session contributes neither.
Overview still reports four sessions under `DEMO-2`, five for project `DEMO`, and six across all projects.

The source read certifies a session with an observed block-0 load.
It rejects separate sessions when their only load is exactly at the observation boundary, their result belongs to an old classifier epoch, their result predates an invalidation, or their newest result refuses classification.

Neither offline replay nor the inline ClickHouse workload executes the physical `FINAL` implementation of a MergeTree table; they do not establish engine, partition, or merge behavior.
