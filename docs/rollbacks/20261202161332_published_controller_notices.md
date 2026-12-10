20261202161332_published_controller_notices adds the table `published_controller_notices`, each notice the daemon publishes to its project's controller, which the controller reads back by the key its delivery names; it writes none of the six, so the block holds over it, and it writes no outbox kind check and inserts no row into `outbox_kinds`; a rollback past it runs the way back of 20261205230000_launch_profile, which the same release adds, then the block of [Rolling back the release that keeps each notice published to the controller](#rolling-back-the-release-that-keeps-each-notice-published-to-the-controller), its own section, and only then the ways back of the earlier releases, newest release first, whatever their stamps.

## Rolling back the release that keeps each notice published to the controller

This release's migration `20261202161332_published_controller_notices.up.sql` adds the table `published_controller_notices`.
The daemon writes a row of each notice it publishes to its project's controller before each publish of it, and the controller reads the notice back by the key its delivery names (`POST /legion/v1/controller/notice`).
The same write deletes the project's rows published more than 72 hours before, the retention of Envoy's stream.
An earlier release names the table in no statement and never reads its rows.

Run the way back below in a rollback to a release that does not hold this migration, with every project's daemon on that database stopped.
On a database that a release newer than this one migrated, first run that release's ways back, as its own rollback section gives them.
This migration's release also adds `20261205230000_launch_profile`, and it is newer than the release that added `20261206031656_next_change_follows_repo` and `20261204192929_pull_requests_by_repository_and_number`, the step commits' release, the status write ids' release, the sign-off wake's release and those that added `20261203182606_release_suspends_claims`, `20261203182604_pod_resume_claim` and `20261203131223_step_suspension_and_delivery_agent`, whatever their stamps, so run [that migration's way back](20261205230000_launch_profile.md#rolling-back-the-release-that-records-each-launchs-role-profile) next, then this one, before the way back of every earlier release, since a rollback runs the newest release's ways back first.
Then run `20261206031656_next_change_follows_repo` ([its rollback page](20261206031656_next_change_follows_repo.md)), then `20261204192929_pull_requests_by_repository_and_number` ([Rolling back the release that keys each pull request by its repository and number](20261204192929_pull_requests_by_repository_and_number.md#rolling-back-the-release-that-keys-each-pull-request-by-its-repository-and-number)), then `20261208143936_step_commits` ([Rolling back the release that names the commits of each step's run](20261208143936_step_commits.md#rolling-back-the-release-that-names-the-commits-of-each-steps-run)), then [the status-write-ids conversion](20261207052802_status_write_ids.md#rolling-back-the-release-that-keeps-the-identities-of-a-next-changes-writes) for each project that rolls back, then `20261206053940_sign_off_wake`, `20261203182606_release_suspends_claims`, `20261203182604_pod_resume_claim`, `20261203131223_step_suspension_and_delivery_agent` and the older releases' ways back, each as its own rollback section gives it, among them that of [the release that records stacked merges](20261203030000_merged_into_issue_base.md#rolling-back-the-release-that-records-stacked-merges) and then that of [the release that ends a branch row GitHub refuses for good](20261202160500_branch_refusals.md#rolling-back-the-release-that-ends-a-branch-row-github-refuses-for-good), each where the rollback runs it.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It is one transaction, and each of its statements runs again with no error.

```sql
begin;
drop table if exists published_controller_notices;
delete from schema_version where version = 20261202161332;
commit;
```

The header of `20261202161332_published_controller_notices.up.sql` carries this same block.

The way back drops the table, with the notices in it, and deletes the migration's version row, so the store is the store the release before migrated and the roll forward creates the table again, empty.
The drop loses nothing the release before uses: the rows are notices of at most 72 hours, which that release never reads.
After the roll forward, a controller that reads back a notice published before the rollback gets no answer for its key, as it gets none for a notice past the retention.
