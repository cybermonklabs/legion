20261204000500_stacked_merge_snapshots, of dispatch://INFRA-5580, clears the merge snapshot (`issues.merge_*`) of each issue whose snapshot's `merge_base` is the branch of another issue's pull request in the same project and repository; it touches none of the six, so the block holds over it, and it writes no outbox kind check and inserts no row into `outbox_kinds`; a rollback past it first runs the way back of each migration above it that the store recorded, newest first, and then the block of [Rolling back the release that clears stacked merge snapshots](#rolling-back-the-release-that-clears-stacked-merge-snapshots), its own section.

## Rolling back the release that clears stacked merge snapshots

This release's migration `20261204000500_stacked_merge_snapshots.up.sql` clears the six merge snapshot columns (`merge_number`, `merge_head`, `merge_sha`, `merge_base`, `merge_repo` and `merged_at`) on each issue whose snapshot came from a merge into another issue's pull request branch in the same project and repository.
Releases before this one saved a merged pull request row as the issue's snapshot whether or not its base was another issue's branch.
Keeping such a snapshot after this release makes merge history read it as the issue's merge and makes a next change start its branch from the other issue's branch.
A snapshot whose base is the default branch, a base of the project's own (no pull request of another issue has it as its branch), the issue's own branch, a branch of another repository or a branch of another project stays.
Where a clear already deleted the base issue's `pull_requests` row, the store no longer holds that branch, so the snapshot stays.

Run the way back below at the rollback, with every project's daemon on that database stopped.
On a database that recorded a migration above this one, first run the way back of each such migration, newest first, as that migration's own rollback section gives it.
Run this one after them, before the way back of [the release that reads the tree's run](20261204000400_tree_run.md#rolling-back-the-release-that-reads-the-trees-run) and before the way back of every migration below it, since the ways back of a rollback run newest first.
A rollback to a release that holds `20261201223437_done_by_checks`, such as legion-v26.92.0, runs after this one the way back of the release that reads the tree's run, then, on a database that recorded them, the ways back in the headers of `20261204000300_delivery_branch.up.sql` ([`docs/rollbacks/20261204000300_delivery_branch.md`](20261204000300_delivery_branch.md)), `20261204000201_waited_starts.up.sql`, `20261204000200_step_wait.up.sql` and `20261204000100_task_held.up.sql` and then the way back of [the release that records the agent of a claim's session](20261203110224_claim_session_agent.md#rolling-back-the-release-that-records-the-agent-of-a-claims-session), in that order, none of which legion-v26.92.0 holds, and then only block A of [the release that closes an issue when its checks pass](../kubernetes.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass), for each project, and no other way back, as that section says.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It is one transaction, and each of its statements runs again with no error.

```sql
begin;
delete from schema_version where version = 20261204000500;
commit;
```

The header of `20261204000500_stacked_merge_snapshots.up.sql` carries this same block.

The way back deletes only this migration's version row, so the roll forward applies the migration again.
A cleared snapshot is not restored, and that loses nothing, because the release before reads a stacked merge as the issue's merge, and that read is the fault this change removes.
