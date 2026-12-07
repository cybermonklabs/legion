20261207034849_workspace_no_reader, of dispatch://INFRA-6764, adds the reason `workspace_no_reader` to the reason check of `idle_release_declines`, the table `workspace_no_reader_observations`, the record of each read of an issue pod that no path could read and of its two notices, and the table `workspace_release_confirmations`, the record of each confirmation a person gave that the workspace of such a pod may go; it touches none of the six, so the block holds over it; a rollback past it first runs the way back of each migration above it that the store recorded, newest first, and then the block of [Rolling back the release that keeps a pod no path can read until a person confirms](#rolling-back-the-release-that-keeps-a-pod-no-path-can-read-until-a-person-confirms), its own section.

## Rolling back the release that keeps a pod no path can read until a person confirms

This release's migration `20261207034849_workspace_no_reader.up.sql` adds the reason `workspace_no_reader` to the reason check of `idle_release_declines`.
A decline for that reason is an idle release, the close of a left pod, or an update round over a drift that does not break the pod, whose read of the issue's workspace found no role shim that answers the read and no launcher that makes it.
The daemon keeps such a pod, and does not read it again on a timer, until a role of the issue starts a turn or a process again, the pod is replaced, or a person confirms that its workspace may go.
The migration adds the table `workspace_no_reader_observations`, one row for each pod of an issue that no path could read: the act that read it, the reader evidence, when the read began, the two outbox rows that told the issue's architect and the project's controller, and how each of those rows ended.
It adds the table `workspace_release_confirmations`, one row for each confirmation a person gave: the pod, who asked (the operator or the controller), the person, the reference to that person's word, the reason, when the daemon took it, the start row and the turn start of the issue's claims when it was taken, and the last act that used it.
The daemon deletes no row of either table.
This release also queues notices of the kind `workspace-no-reader`, a `notice` row to the architect and a `controller_notice` row to the controller.

The release before knows two reasons: it reads a decline of any other reason over a pod with a live role as a decline for unpushed work, which only a role's act ends, and over a pod with no live role as no decline at all.
It reads neither table.
It decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`) and does not know the kind `workspace-no-reader`, so a notice of that kind left queued fails its decode at every attempt.

The way back drops the two tables, and they are the only record of who confirmed the release of a pod, and when.
Copy both tables out before you run it, with every project's daemon on that database stopped:

```
psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 \
  -c "\copy workspace_no_reader_observations to 'workspace_no_reader_observations.csv' csv header" \
  -c "\copy workspace_release_confirmations to 'workspace_release_confirmations.csv' csv header"
```

Keep the two files with the record of the rollback.

Run the way back below in a rollback to a release that does not hold this migration, with every project's daemon on that database stopped and before the earlier image is pinned.
A rollback runs the way back of each migration that the store recorded and that the release it goes to does not hold, newest first, each as that migration's own rollback section gives it.
Run this one after the ways back of the migrations above it that the rollback runs, and before the way back of every migration below it.
It must run before the way back of [the release that keeps no saved workspace](../kubernetes.md#rolling-back-the-release-that-keeps-no-saved-workspace), which drops `idle_release_declines`.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It is one transaction, and each of its statements runs again with no error.

```sql
begin;
delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'workspace-no-reader';
update idle_release_declines set reason = 'workspace_unread' where reason = 'workspace_no_reader';
alter table idle_release_declines drop constraint if exists idle_release_declines_reason_check;
alter table idle_release_declines add constraint idle_release_declines_reason_check check (reason in ('unpushed_work', 'workspace_unread'));
drop table if exists workspace_release_confirmations;
drop table if exists workspace_no_reader_observations;
delete from schema_version where version = 20261207034849;
commit;
```

The header of `20261207034849_workspace_no_reader.up.sql` carries this same block.

The way back deletes each unsent `workspace-no-reader` notice and controller notice, which the release before does not decode.
It writes each `workspace_no_reader` decline as `workspace_unread`, which the release before reads as a failed read and reads again after an hour, and it writes the reason check again as `20261123050533_idle_release_keeps_no_workspace` wrote it.
It drops the two tables and deletes this migration's version row, so the roll forward applies the migration again, with both tables empty.
After the roll forward, the daemon tells the architect and the controller again of each pod that no path can read, since no observation names it, and a person confirms it again.
