# Rolling back the release that records each task's merge and branch

This release writes, on every `plan_record` row, whether each task's work merges by itself and the branch it works on: each task of the row's `tasks` carries `merges` and `branch`, `""` for a task that has not started (`PlanRecordTask` in `record/outbox_dispatch.go`).
It writes the row again each time a task starts, so Dispatch holds the branch the start gave the task.
A waiting issue of another project reads both back from Dispatch's issue read (`plan`), and its wait ends when every planned merge of its blocker is on the blocker's default branch.
The release before decodes a `plan_record` row strictly (`DisallowUnknownFields` in `record/outbox.go`) and its `PlanRecordTask` has neither member.
A decode error is no permanent refusal for that kind (`permanentRefusal` in `internal/daemon/outbox.go`), so each such row still queued at the rollback fails at every attempt and is retried on its backoff until the roll forward, and that run's plan never reaches Dispatch.
This change runs no migration of its own: the column `blocker_merges.planned` belongs to `20261214041717_blocker_merges`, whose way back drops its table.

Deploy Dispatch first, then the daemon.
A Dispatch of the release before ignores `merges` and `branch`, members its plan write does not declare, so it stores each plan this release's daemon writes to it with neither recorded, and its issue read serves no `plan`.
A waiting issue whose blocker's plan Dispatch does not serve counts the blocker as one planned merge, from any branch, with no pull request of it open: the rule of the release before.
With Dispatch first, every plan this release's daemon writes reaches a Dispatch that stores the members.

At the rollback, with the project's daemon stopped and before the earlier image is pinned, run [plan_merges_way_back.sql](../../../packages/daemon/internal/store/plan_merges_way_back.sql) once, with `<PROJECT>` the key of the project whose daemon rolls back.
It takes `merges` and `branch` off each task of each queued `plan_record` row of that project and leaves the rest of the row as it was.
The outbox is shared by every project's daemon on the database, so the statement takes the rows of the project that rolls back alone (`split_part(issue, '-', 1)` is a row's project, since a project key holds no hyphen).
A second run changes nothing.
A rollback below the release that records each task's needs runs [that release's way back](rolling-back-the-release-that-records-each-tasks-needs.md#rolling-back-the-release-that-records-each-tasks-needs) after this one.

From the repository root, print the procedure for inspection with the project's key in place of `LEGION`, then run it through the credential-free URL and `PGPASSFILE` described in [Reaching the daemon's database by hand](../../kubernetes.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/plan_merges_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/plan_merges_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

The statement strips the members rather than deleting the rows because each row is a write of a run's plan to Dispatch, not a copy Dispatch already holds.
A stripped row is the write the release before would have made, and what Dispatch does with it depends on the plan's version it holds (`PutPlan` in `packages/envoy/internal/dispatch/workflowstore/plans.go`).
A stripped row at that version, or below it, changes nothing there: the merges and branches Dispatch holds for that plan stay, since that write names neither.
A stripped row of a higher version, a later version of the owner's plan that this release took and had not yet written to Dispatch, replaces the plan's tasks whole, so Dispatch then holds no merge or branch of any task of that plan; so does a stripped row that is the plan's first write, and each later version the release before writes after the rollback.
A waiting issue of another project whose daemon stays on this release keeps reading the merges and branches Dispatch holds; a plan whose tasks Dispatch holds no merge or branch of counts as one planned merge, from any branch.
