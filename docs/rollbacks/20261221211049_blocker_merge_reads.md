# Rolling back the release that publishes issue generations

The daemon queues a `state_change` with the `generation` field on an issue's first write and whenever its generation changes, even if `blocker_merge_ends_wait` is off.
The earlier daemon rejects that field and retries the row without delivering it.
That row holds up every later state event for the project, including the earlier daemon's boot event.

After stopping the daemons in [the rollback procedure](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), run [generation_way_back.sql](../../packages/daemon/internal/store/generation_way_back.sql) once for each project rolling back, before starting the earlier image.
Replace `<PROJECT>` with that project's `project` key from `legion.yaml`.
The procedure removes `generation` from the project's queued changes and preserves the remaining fields in order.
It deletes a row only if `generation` was its only change, because the earlier daemon rejects empty changes too.
A deleted row leaves a gap in the event sequence, so Dispatch takes a fresh state snapshot when it sees the gap.

From the repository root, print the procedure with your project key in place of `LEGION`, then run it with the connection details from [Reaching the daemon's database by hand](../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/generation_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/generation_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

If every project sharing the database rolls back past this release, also run the printed way back of [`20261221211049_blocker_merge_reads.up.sql`](../../packages/daemon/internal/store/migrations/20261221211049_blocker_merge_reads.up.sql) in its normal order.
If any daemon will stay on this release, leave the two tables and the migration's version row in place for it.
