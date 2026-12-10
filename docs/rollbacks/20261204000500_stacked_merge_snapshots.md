20261204000500_stacked_merge_snapshots, of dispatch://INFRA-5580, clears the merge snapshot (`issues.merge_*`) of each issue whose snapshot's `merge_base` is the branch of another issue's pull request in the same project and repository; it touches none of the six, so the block holds over it, and it writes no outbox kind check and inserts no row into `outbox_kinds`; a rollback past it first runs the ways back the store recorded of the releases that reached main after it, newest release first, `20261208143936_step_commits`, then `20261207052831_step_runs` ([the step-run way back](20261207052831_step_runs.md#rolling-back-the-release-that-stores-one-row-for-each-run-of-a-step)), then 20261203182606_release_suspends_claims, then 20261203182604_pod_resume_claim, then 20261203131223_step_suspension_and_delivery_agent, then those of the other migrations above it, and then the block of [Rolling back the release that clears stacked merge snapshots](#rolling-back-the-release-that-clears-stacked-merge-snapshots), its own section.
Run each way back only where the store recorded its migration and the destination release does not hold it.
After the step-run way back, run `20261205150818_merge_forward_own`, `20261205150814_plan_roles`, [`20261207052802_status_write_ids`](20261207052802_status_write_ids.md#rolling-back-the-release-that-keeps-the-identities-of-a-next-changes-writes) for each project that rolls back, and [sign-off wake](20261206053940_sign_off_wake.md) in that order, before `20261203182606_release_suspends_claims`.

## Rolling back the release that clears stacked merge snapshots

This release's migration `20261204000500_stacked_merge_snapshots.up.sql` clears the six merge snapshot columns (`merge_number`, `merge_head`, `merge_sha`, `merge_base`, `merge_repo` and `merged_at`) on each issue whose snapshot came from a merge into another issue's pull request branch in the same project and repository.
Releases before this one saved a merged pull request row as the issue's snapshot whether or not its base was another issue's branch.
Keeping such a snapshot after this release makes merge history read it as the issue's merge and makes a next change start its branch from the other issue's branch.
A snapshot whose base is the default branch, a base of the project's own (no pull request of another issue has it as its branch), the issue's own branch, a branch of another repository or a branch of another project stays.
Where a clear already deleted the base issue's `pull_requests` row, the store no longer holds that branch, so the snapshot stays.

Run the way back below in a rollback to a release that does not hold this migration, with every project's daemon on that database stopped.
Which ways back a rollback runs depends on the release it goes to: `git ls-tree -r --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` that release's tag, lists the migrations that release holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
A rollback runs the way back of each migration that the store recorded and that release does not hold, newest first, whatever its version (a version number does not say which release added a migration, so one below `20261201223437_done_by_checks`, such as `20261201090000_run_retro_beside_merge`, can be one of them), each as that migration's own rollback section gives it, and at the place of `20261201223437` in that order block A of [the release that closes an issue when its checks pass](20261201223437_done_by_checks.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass) for each project, and block B only where that release does not hold `20261201223437` either, as that section says.
First run the way back of `20261208143936_step_commits` ([Rolling back the release that names the commits of each step's run](20261208143936_step_commits.md#rolling-back-the-release-that-names-the-commits-of-each-steps-run)), where the rollback requires it, then [the step-run way back](20261207052831_step_runs.md#rolling-back-the-release-that-stores-one-row-for-each-run-of-a-step).
Run this one after the ways back the rollback runs of the releases that reached main later, and before the way back of [the release that reads the tree's run](20261204000400_tree_run.md#rolling-back-the-release-that-reads-the-trees-run) and of the older ones below it, since a rollback runs the ways back newest release first, whatever their stamps.
Of those later releases, first run the ways back of `20261205150818_merge_forward_own`, then `20261205150814_plan_roles`, then [`20261207052802_status_write_ids`](20261207052802_status_write_ids.md#rolling-back-the-release-that-keeps-the-identities-of-a-next-changes-writes) for each project that rolls back, and then `20261206053940_sign_off_wake`, where the store recorded them and the release the rollback goes to does not hold them.
Next run those of `20261203182606_release_suspends_claims`, then `20261203182604_pod_resume_claim`, then `20261203131223_step_suspension_and_delivery_agent`, where the rollback runs them: their releases reached main after this one despite their lower stamps.
Then run those of the other migrations above this one, where the rollback runs them: `20261207001429_production_check_of_each_merge`, then `20261205212853_claim_launch_failure_times`, then `20261205174728_release_cyber_policy_holds`, then `20261205154717_claim_starting_since`, then `20261204085751_cap_prompt`, and then this one.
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
