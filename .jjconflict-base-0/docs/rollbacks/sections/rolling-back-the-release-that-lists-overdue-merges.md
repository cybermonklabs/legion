# Rolling back the release that lists overdue merges

A controller tick can include `stalledMerges`, the merge tasks that still look open and overdue in the daemon's record.
An earlier daemon does not recognize this field in a queued controller notice and cannot send that notice.

Stop the daemons that use the database, as [The ways back a rollback runs](../../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) describes.
Before starting the earlier release, run [the SQL procedure](../../../packages/daemon/internal/store/stalled_merge_way_back.sql) once for each project that rolls back.
Replace `LEGION` below with the project's key from `legion.yaml`.
Use the PostgreSQL URL and `PGPASSFILE` from [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand).
Run these commands in Bash at the repository root.

```bash
set -o pipefail
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/stalled_merge_way_back.sql |
  PGPASSFILE='<pgpass file>' psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

This keeps the rest of each tick notice and does not change any task or pull request record.
