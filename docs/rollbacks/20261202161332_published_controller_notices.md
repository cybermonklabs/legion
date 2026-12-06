20261202161332_published_controller_notices adds the table `published_controller_notices`, each notice the daemon publishes to its project's controller, which the controller reads back by the key its delivery names; it writes none of the six, so the block holds over it, and it writes no outbox kind check and inserts no row into `outbox_kinds`; a rollback past it first runs the way back of each migration above it that the store recorded, newest first, and then the block of [Rolling back the release that keeps each notice published to the controller](#rolling-back-the-release-that-keeps-each-notice-published-to-the-controller), its own section.

## Rolling back the release that keeps each notice published to the controller

This release's migration `20261202161332_published_controller_notices.up.sql` adds the table `published_controller_notices`.
The daemon writes a row of each notice it publishes to its project's controller before each publish of it, and the controller reads the notice back by the key its delivery names (`POST /legion/v1/controller/notice`).
The same write deletes the project's rows published more than 72 hours before, the retention of Envoy's stream.
An earlier release names the table in no statement and never reads its rows.

Run the way back below in a rollback to a release that does not hold this migration, with every project's daemon on that database stopped.
On a database that recorded a migration above this one, first run the way back of each such migration, newest first, as that migration's own rollback section gives it, the way back of [the release that records stacked merges](20261203030000_merged_into_issue_base.md#rolling-back-the-release-that-records-stacked-merges) the last of them where the store recorded it.
Run this one after them, before the way back of [the release that ends a branch row GitHub refuses for good](20261202160500_branch_refusals.md#rolling-back-the-release-that-ends-a-branch-row-github-refuses-for-good) and of every migration below it, since the ways back of a rollback run newest first.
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
