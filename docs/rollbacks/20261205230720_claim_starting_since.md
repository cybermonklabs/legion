20261205230720_claim_starting_since adds the column `claims.starting_since`, the moment a claim's start under way began, which the slots reading dates a working holder by; it touches none of the six, so the block holds over it, and it writes no outbox kind check and inserts no row into `outbox_kinds`; a rollback past it first runs the way back of each migration above it that the store recorded, newest first, and then the block of [Rolling back the release that dates a claim's start](#rolling-back-the-release-that-dates-a-claims-start), its own section.

## Rolling back the release that dates a claim's start

This release's migration `20261205230720_claim_starting_since.up.sql` adds `claims.starting_since`, the moment a claim's start under way began.
The claim store's write stamps it with its own `now()` on the move into a state of a start that has not reached its agent's ready (`queued`, `launch_uncertain`, `launching`, `shim_connected` or `registered`) from a state that is none of them, keeps it on a move between two of them, and clears it on a write in any other state.
The slots reading dates a holder working on such a start by it.
The migration fills nothing, so a start under way at the upgrade reads with no time until it ends.
An earlier release names each column of `claims` it reads and writes, so it neither reads nor writes this one.

Run the way back below in a rollback to a release that does not hold this migration, with every project's daemon on that database stopped.
Which ways back a rollback runs depends on the release it goes to: `git ls-tree --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` that release's tag, lists the migrations that release holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
A rollback runs the way back of each migration above `20261201223437_done_by_checks` that the store recorded and that release does not hold, newest first, each as that migration's own rollback section gives it, then block A of [the release that closes an issue when its checks pass](../kubernetes.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass) for each project, and block B only where that release does not hold `20261201223437` either, as that section says.
Run this one after the ways back of the migrations above it that the rollback runs, before the way back of [the release that clears stacked merge snapshots](20261204000500_stacked_merge_snapshots.md#rolling-back-the-release-that-clears-stacked-merge-snapshots) and before the way back of every migration below it, since the ways back of a rollback run newest first.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It is one transaction, and each of its statements runs again with no error.

```sql
begin;
alter table claims drop column if exists starting_since;
delete from schema_version where version = 20261205230720;
commit;
```

The header of `20261205230720_claim_starting_since.up.sql` carries this same block.

The way back drops the column, since an earlier release writes claims without it: a moment left in it would outlive the start it dated and read as an older start after the roll forward.
It deletes the migration's version row, so the roll forward applies the migration again and adds the column empty, and a start under way then reads with no time until it ends, as at the first upgrade.
