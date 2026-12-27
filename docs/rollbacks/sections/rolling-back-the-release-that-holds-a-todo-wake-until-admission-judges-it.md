# Rolling back the release that holds a todo wake until admission judges it

This release holds a controller `todo` notice in the outbox until an admission pass judges whether a slot is free.
The held row's `next_at` is `2100-01-01 00:00:00+00`, not a publication deadline.
Its payload is a normal controller todo notice, and its `created_at` is the original event's time.
This change adds no database migration.
An earlier daemon understands the payload but never releases a held row, which would suppress later todo notices for that project.

At the rollback, with the project's daemon stopped and before the earlier image is pinned, run [todo_wake_way_back.sql](../../../packages/daemon/internal/store/todo_wake_way_back.sql) once, with `<PROJECT>` the Dispatch key of the project whose daemon rolls back.
Do not run it while that project's daemon is running.
It makes only that project's held controller todo notices due at their original event time plus 30 seconds.
The outbox is shared by every project's daemon on the database, so the statement takes only the rows of the project that rolls back (`split_part(issue, '-', 1)` is the row's project, since a project key holds no hyphen).
The statement changes neither the issue nor the payload, and leaves other projects, other notice kinds and already-released rows untouched.
A second run changes nothing.
The earlier daemon publishes each released notice when it is due, or at its next outbox turn if the original due time has passed.

From the repository root, print the procedure for inspection with the project's key in place of `LEGION`, then run it through the credential-free URL and `PGPASSFILE` described in [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/todo_wake_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/todo_wake_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```
