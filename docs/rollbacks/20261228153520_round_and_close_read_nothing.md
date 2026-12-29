# Rolling back the release whose update round and left-pod close read no workspace

Take a database snapshot before the upgrade if you need to recover retired outbox rows or hold history.
The migration changes only the outbox index predicate.
It keeps the tables an earlier daemon reads and writes for its workspace read, so an earlier daemon can still use them for its project.
Each daemon of this release settles only its own project's queued workspace checks and notices, held streaks and replacement-record read fields at boot, after taking its leader epoch and before starting the outbox.

1. Let the new daemon finish every pending pod-fenced `end_session` row.
   The earlier daemon does not understand its pod identity field.
   The way back refuses to run while one of these rows remains.
   Do not strip the field: it prevents the stop from affecting a different pod.

   ```sql
   select id, issue from outbox
   where kind = 'supervise' and payload->>'op' = 'end_session' and payload ? 'podUid';
   ```

2. Stop every daemon that writes to the database.

3. Run the transaction in the last paragraph of the [migration header](../../packages/daemon/internal/store/migrations/20261228153520_round_and_close_read_nothing.up.sql) with `psql -X -v ON_ERROR_STOP=1` before you start the earlier daemon.
   If you are rolling back more than one migration, run the transactions newest first.

The transaction restores the earlier outbox index and removes the migration's version entry.
It keeps the queued stops and suspensions that the earlier daemon can read.
It does not restore retired checks or notices, removed replacement-record fields, or ended hold streaks.
The earlier daemon reads workspaces again after it starts.
