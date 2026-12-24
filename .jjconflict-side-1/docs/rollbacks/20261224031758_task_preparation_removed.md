# 20261224031758_task_preparation_removed

## Before upgrading each database

Run the read-only [task preparation precheck](../../packages/daemon/internal/store/task_preparation_precheck.sql) against each database that the release will upgrade.
Run it as the migration user, with the same search path.
For example, from the repository root:

```sh
psql -X -v ON_ERROR_STOP=1 -f packages/daemon/internal/store/task_preparation_precheck.sql
```

The query returns one row.
`blocked_tasks` must be zero.
It counts unstarted tasks that read a pull request, merge the issue's work, or join several inputs without an `implementer` step that prepares the branch.
It also counts tasks without that preparation step that are waiting to restart and have no open pull request for that start.

## If the upgrade reports `pull request preparation required`

The message names the issue, generation, task, and step.
The failed migration does not commit.
Earlier migrations in the same upgrade may already have committed.

1. Stop the daemons that share the database.
   Use the [rollback procedure](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs) to compare the recorded migrations with those in the release you were upgrading from.
   Run the applicable ways back in reverse application order, not reverse version order.
   Do not run a way back for this uncommitted migration.
   Then start the release you were upgrading from.

2. Have the architect register a plan version with the built-in `implementer` before the first step that checks the joined inputs or reads the task's pull request.
   Assign that step to prepare the branch and open the pull request.
   If the earlier release records the task as running or held, stop it before changing its steps.
   Keep qualifying attestations for the implementation work in the input tasks.
   The reviewer after preparation attests the prepared task, not those inputs.

3. Rerun the precheck until it reports zero.
   Stop the daemons that share the database and upgrade again.
   Do not delete plan rows or mark the migration applied by hand.

## After the migration commits

A rollback restores the earlier outbox index but does not recreate deleted branch-preparation rows.
Stop every daemon that shares the database before running the way back.
Keep the architect's preparation step in any plan that already uses it.
