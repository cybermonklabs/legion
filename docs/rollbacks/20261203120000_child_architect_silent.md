20261203120000_child_architect_silent adds the column `claims.silent_reported_at`, and it touches none of the six, so the block holds over it; a rollback past it first runs the way back of each migration above it that the store recorded, newest first, and then the block of [Rolling back the release that reports a silent child architect](#rolling-back-the-release-that-reports-a-silent-child-architect), its own section.

## Rolling back the release that reports a silent child architect

The release that reports a silent child architect is the one whose migration `20261203120000_child_architect_silent` adds the column `claims.silent_reported_at`.
It reports a child issue's own architect claim that starts no turn for `worker_silence_minutes` after the daemon owes it a notice, a role message or a task, in a `child-architect-silent` notice (`record.ChildArchitectSilentNotice`) to the architect above the child, or in a `controller_notice` row to the project's controller where no architect above the child holds its role.
The column holds the report while it stands, and until the claim starts a turn the daemon sends the child's notices to the architect above it.
The same release starts again a tree root's architect that its own exit suspended, on a message, a notice or a task, and the `supervise` start of such a wake carries `exitWake` (`record.SuperviseRequest.ExitWake`), which makes the start finish without acting once the claim is no longer suspended by its exit.

**Those queued rows must go before the earlier image is pinned.**
The release before decodes an outbox payload strictly (`record.DecodeOutboxPayload`, `DisallowUnknownFields` in `record/outbox.go`) and knows neither the notice kind `child-architect-silent` nor a `supervise` row's `exitWake`.
So it fails each such row at every attempt.
A start row holds its issue's lifecycle lane behind it, and a `notice` row of that kind fails every state read that passes it as well (`WaitingNotices`, `pacedCatchUps`).
That release names its columns in every write, so it boots with `silent_reported_at` standing, and it never clears the column.
Run the block below with every daemon of the database stopped and before the release before starts, in one `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1` session, with the database as [Reaching the daemon's database by hand](../kubernetes.md#reaching-the-daemons-database-by-hand) gives it:

```sql
begin;
delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'child-architect-silent';
alter table claims drop column if exists silent_reported_at;
delete from schema_version where version = 20261203120000;
delete from outbox where kind = 'supervise' and payload ? 'exitWake';
commit;
```

The way back in the header of `20261203120000_child_architect_silent.up.sql` (`migrations.WayBack`), its last paragraph, runs the first three statements as one transaction of their own.
The fourth is the way back of a payload key, which no migration writes, and the doc of `record.SuperviseRequest.ExitWake` names this section for it.
The outbox deletes the rows it finished, so each row the deletes take is one still to run.
The block drops the column, and every mark with it, and deletes the migration's version row and no kind of `outbox_kinds`, so a roll forward applies the migration again.
A second run changes nothing.

**What the rollback costs.**
Each report still queued is lost: the architect above the child, or the controller, is not told of it.
With the column dropped, the silence sweep of a roll forward reports a child's architect claim that is still silent past the bound again.
Each exit's wake still queued is lost too: its tree root's architect stays suspended, marked for its message, until an operator or the controller resumes it, as the release before leaves every such architect.

**Every daemon sharing the database moves together.**
Several projects' daemons can share one database ([Daemon-launched controller](../kubernetes.md#daemon-launched-controller), step 3), and `outbox` and `claims` hold the rows of every project, so the block acts on the rows of every project.
Roll back, and roll forward, every daemon of one database in the same change, and run the block only when all of those daemons are stopped.
