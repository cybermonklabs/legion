20261204000500_stacked_merge_snapshots clears the merge snapshot (`issues.merge_*`) of each issue whose snapshot's `merge_base` is the branch of another issue's pull request in the same project and repository, and a rollback past it runs the block of [Rolling back the release that clears stacked merge snapshots](#rolling-back-the-release-that-clears-stacked-merge-snapshots), its own section.
It touches none of the six, so the block holds over it, and it writes no outbox kind check and inserts no row into `outbox_kinds`.
Before that block, a rollback past it runs the ways back the store recorded of the releases that reached main after it, newest release first.
It first follows [the release rollback order](20261207052831_step_runs.md#release-rollback-order), from `20261210084214_legacy_reviewer_runs` through `20261204062900_join_wait`, before the older main releases' ways back.
Run each way back only where the store recorded its migration and the destination release does not hold it.

## Rolling back the release that clears stacked merge snapshots

This release's migration `20261204000500_stacked_merge_snapshots.up.sql` clears the six merge snapshot columns (`merge_number`, `merge_head`, `merge_sha`, `merge_base`, `merge_repo` and `merged_at`) on each issue whose snapshot came from a merge into another issue's pull request branch in the same project and repository.
Releases before this one saved a merged pull request row as the issue's snapshot whether or not its base was another issue's branch.
Keeping such a snapshot after this release makes merge history read it as the issue's merge and makes a next change start its branch from the other issue's branch.
A snapshot whose base is the default branch, a base of the project's own (no pull request of another issue has it as its branch), the issue's own branch, a branch of another repository or a branch of another project stays.
Where a clear already deleted the base issue's `pull_requests` row, the store no longer holds that branch, so the snapshot stays.

Run the way back below in a rollback to a release that does not hold this migration, with every project's daemon on that database stopped.
Which ways back a rollback runs depends on the release it goes to: `git ls-tree -r --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` that release's tag, lists the migrations that release holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
A rollback runs the way back of each migration that the store recorded and that release does not hold, newest first, whatever its version (a version number does not say which release added a migration, so one below `20261201223437_done_by_checks`, such as `20261201090000_run_retro_beside_merge`, can be one of them), each as that migration's own rollback section gives it, and at the place of `20261201223437` in that order block A of [the release that closes an issue when its checks pass](20261201223437_done_by_checks.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass) for each project, and block B only where that release does not hold `20261201223437` either, as that section says.
Run this one after the required ways back of `20261210084214_legacy_reviewer_runs` through `20261204062900_join_wait`, then the older main releases in [the release rollback order](20261207052831_step_runs.md#release-rollback-order) and their own pages' order.
Run it before [the tree-run way back](20261204000400_tree_run.md#rolling-back-the-release-that-reads-the-trees-run) and the remaining older ways back.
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
