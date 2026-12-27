# Rolling back the release that reads whether a stacked change reached the default branch

This release queues a `stacked_carry_read` row when a done child's production check waits on the branch of another task of its parent and the merge of the parent's task that merges into the default branch may carry the change (`readStackedCarry` in `internal/workflow/pullrequest.go`, `StackedCarryRead` in `record/outbox_pull_requests.go`).
The row asks GitHub whether the head of that merge holds the merge commit on which the wait stands; where it does, the answer opens the child's check, and otherwise the architect is told and the wait stands for a later merge of its branch.

The release before decodes an outbox payload strictly (`record.DecodeOutboxPayload`), has no `stacked_carry_read` kind, and puts it in no outbox lane (`laneKinds` in `record/outbox.go`), so it never runs such a row: one left in place would wait through the rollback and run at the roll forward for a wait that may have moved since.
This change runs no migration and changes no column, so no dump and no `alter table` belong here.

At the rollback, with the project's daemon stopped and before the earlier image is pinned, run [stacked_carry_read_way_back.sql](../../../packages/daemon/internal/store/stacked_carry_read_way_back.sql) once, with `<PROJECT>` the key of the project whose daemon rolls back.
It deletes each queued `stacked_carry_read` row of that project and no row of another project; a second run changes nothing.
The wait each deleted row was to judge stays on its branch, as the release before leaves it: that child's production check opens only if a later merge of that branch carries it.
The roll forward alone queues no read again; a later return of the child to done can.
Run this procedure before any migration's way back the rollback runs: the way back of `20261211095539_outbox_project` drops the `project` column it filters on, and the way back of `20261207062440_drop_outbox_kinds` restores a foreign key that refuses any queued `stacked_carry_read` row of any project with SQLSTATE 23503.
So for a rollback that runs that way back, stop every project's daemon on the database and run the procedure once for each project; a rollback of one project's image alone needs it for that project only.

From the repository root, print the procedure for inspection with the project's key in place of `LEGION`, then run it through the credential-free URL and `PGPASSFILE` described in [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/stacked_carry_read_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/stacked_carry_read_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```
