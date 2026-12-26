# Rolling back the release that wakes a root architect its own exit stopped

This release starts again a tree root's architect that its own exit suspended, on a message to its role topic, a message to its session or on a topic it follows, a notice the daemon holds for it, or a task.
The `supervise` start that such a message queues carries `exitWake` (`record.SuperviseRequest.ExitWake`), which makes the start finish without acting once the claim is no longer suspended by its exit.
This change adds no database migration.

### Rolling back kept-delivery correlation

An older daemon that knows `exitWake` but not `keptDeliveryId` rejects a queued `supervise` start containing `keptDeliveryId`: outbox decoding rejects unknown fields. Before pinning that image, let the newer daemon finish those starts for the project. Stop that daemon and confirm that no queued `supervise` start for the project still has the `keptDeliveryId` key. If any remain, keep the newer image and resolve what is holding them; do not delete the starts to make the downgrade pass. If the target also predates `exitWake`, follow the separate procedure below.

Older listeners omit `keptDeliveryId`. The newer daemon accepts their wake reports under the same authorization and can still start the role. It does not record a kept-delivery ID for that launch: the wake report ID is not the stored message's ID.

### Rolling back exit wakes

The release before decodes an outbox payload strictly (`record.DecodeOutboxPayload`, `DisallowUnknownFields` in `record/outbox.go`) and knows no `exitWake`, so it fails each such start at every attempt, and the start holds its issue's lifecycle lane behind it.
At the rollback, with the project's daemon stopped and before the earlier image is pinned, run [exit_wake_way_back.sql](../../../packages/daemon/internal/store/exit_wake_way_back.sql) once, with `<PROJECT>` the key of the project whose daemon rolls back.
It deletes each unfinished `supervise` start that carries `exitWake` for that project.
The outbox is shared by every project's daemon on the database, so the statement takes only the rows of the project that rolls back (`split_part(issue, '-', 1)` is the row's project, since a project key holds no hyphen).
The outbox deletes finished rows, so each row the statement deletes is one still to run.
A second run changes nothing.

From the repository root, print the procedure for inspection with the project's key in place of `LEGION`, then run it through the credential-free URL and `PGPASSFILE` described in [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/exit_wake_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/exit_wake_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

**What the rollback costs.**
Each exit wake still queued is lost: its tree root's architect stays suspended, marked for its message, until an operator or the controller resumes it, as the release before leaves every such architect.
