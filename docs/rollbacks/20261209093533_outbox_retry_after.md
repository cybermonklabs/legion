20261209093533_outbox_retry_after adds the column `outbox.retry_after_at`, the send floor of one logical role-message send, kept apart from `next_at`, which stays the row's next local evaluation, and gives each pending row of a publishing kind whose send was attempted and is due in the future a floor of that due time; it touches none of the six, so the block holds over it, and it writes no outbox kind check and inserts no row into `outbox_kinds`; a rollback past it first runs the ways back of each release after its own that the target release does not hold, newest release first, and then the block of [Rolling back the release that keeps the send floor of each role message](#rolling-back-the-release-that-keeps-the-send-floor-of-each-role-message), its own section.

## Rolling back the release that keeps the send floor of each role message

This release's migration `20261209093533_outbox_retry_after.up.sql` adds `outbox.retry_after_at`, the absolute wait a server's answer set for one logical role-message send, before which the send gate refuses that send another HTTP request.
`next_at` stays the send's next local evaluation, so an obsolete or expired message can end before its floor permits another request.
The nine publishing kinds (`notice`, `role_message`, `phase_ended`, `hook_prompt`, `cap_prompt`, `update_ask`, `controller_notice`, `merge_queue_removal` and `merge_forward`) keep a floor for their own row id, and a Notice copy keeps the floor of its logical id, `coalesce(resend_of, id)`.
The floor is a column alone: no scheduler member enters a Notice's JSON, and the migration writes no payload.
A pending row of these kinds whose send was attempted can come from a sender that kept a server's wait only in `next_at`, so the migration keeps each such row's future due time as its floor, a conservative barrier rather than a `Retry-After` it infers, and the copies of one Notice share the latest of their barriers.
It keeps the exact pacing sentinel of a never-attempted catch-up, and every lease, attempt count, key, creation time and payload, as they are.
It makes an unleased continuation due for local evaluation now, and leaves a leased row to its runner until that lease ends.

**No floor-unaware sender runs beside this release.**
The release before names each column of `outbox` it reads and writes, so its SQL still runs with this column in place, but it does not keep the floor: it can bring a row due now (`ExpediteOutbox` in `record/store.go`), which erases the wait that row's `next_at` held, and send before the server's wait has ended.
So the roll forward stops every writer of the database's outbox under the hold of its project and database before it migrates, and replaces each writer's process with this release before it releases that hold.
The hold alone does not prove that an earlier HTTP request's effect ended.
Several projects' daemons can share one database, and the guard below reads every project's rows, so every daemon that writes the database is such a writer, whatever its project.

Run the way back below in a rollback to a release that does not hold this migration, with every daemon that writes the database stopped, those of this release first, so that no floor is written after the guard reads them.
Which ways back a rollback runs depends on the release it goes to: `git ls-tree -r --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` that release's tag, lists the migrations that release holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
A rollback runs the way back of each migration that the store recorded and that release does not hold, newest first, whatever its version (a version number does not say which release added a migration, so one below `20261201223437_done_by_checks`, such as `20261201090000_run_retro_beside_merge`, can be one of them), each as that migration's own rollback section gives it, and at the place of `20261201223437` in that order block A of [the release that closes an issue when its checks pass](20261201223437_done_by_checks.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass) for each project, and block B only where that release does not hold `20261201223437` either, as that section says.
The ways back of each release after this one that the target release does not hold run first, newest release first, as each one's own rollback section orders them.
Then run this one, before every remaining way back required for the target release.
It touches only `outbox.retry_after_at` and this migration's version row, which no other way back reads or writes, so it changes nothing another way back depends on.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It is one transaction.
Its guard aborts the whole of it while any row's floor lies in the future, and leaves the column, this migration's version row and every pending message as they were.
`select max(retry_after_at) from outbox` names the moment the last floor passes: keep every writer stopped, and run the block again after it.
Once every floor has passed, it drops the column and deletes this migration's version row, and nothing else.
A run after that fails at the guard's read of the column it dropped, and changes nothing.

```sql
begin;
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM outbox WHERE retry_after_at > now()) THEN
    RAISE EXCEPTION 'outstanding send floors prohibit a floor-unaware downgrade';
  END IF;
END;
$$;
alter table outbox drop column retry_after_at;
delete from schema_version where version = 20261209093533;
commit;
```

The header of `20261209093533_outbox_retry_after.up.sql` carries this same block.

The way back leaves each logical send's terminal marker, the `processed_events` row of source `outbox-notice-ended` that records that a logical Notice ended without publication, and the release before reads no such row.
After the rollback the release before keeps a server's wait only in `next_at`, as it did.
Re-upgrading is safe: the roll forward applies the migration again, under the same hold, and takes the future due time of each pending row of these kinds whose send was attempted as its floor again.
A production rollback still needs its normal approval.
