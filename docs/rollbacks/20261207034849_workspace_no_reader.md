20261207034849_workspace_no_reader, of dispatch://INFRA-6764, adds the reason `workspace_no_reader` to the reason check of `idle_release_declines`, the table `workspace_no_reader_observations`, the record of each read of an issue pod that no path could read and of its two notices, and the table `workspace_release_confirmations`, the record of each confirmation a person gave that the workspace of such a pod may go; it touches none of the six, so the block holds over it; a rollback past it runs the block of [Rolling back the release that keeps a pod no path can read until a person confirms](#rolling-back-the-release-that-keeps-a-pod-no-path-can-read-until-a-person-confirms), its own section, after the ways back of later releases, including 20261211010000_claim_launched_definition, 20261205150818_merge_forward_own and 20261205150814_plan_roles, and before the ways back of earlier releases, each where recorded and absent from the target release.

## Rolling back the release that keeps a pod no path can read until a person confirms

This release's migration `20261207034849_workspace_no_reader.up.sql` adds the reason `workspace_no_reader` to the reason check of `idle_release_declines`.
It adds the tables `workspace_no_reader_observations` and `workspace_release_confirmations`.
For the no-reader rules and the fields of these records, see [A pod no reader can read](../kubernetes.md#a-pod-no-reader-can-read).
The outbox kinds affected by this rollback are `notice` and `controller_notice`, with notice kind `workspace-no-reader`.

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
A rollback undoes the newest release to reach main first, whatever its migration stamps, so where it crosses them it runs the ways back of `20261211010000_claim_launched_definition`, then `20261205150818_merge_forward_own`, then `20261205150814_plan_roles`, before this one.
Run this one after the ways back of later releases and before those of earlier releases, regardless of their migration stamps, each where recorded and absent from the target release.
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
After the roll forward, follow [A pod no reader can read](../kubernetes.md#a-pod-no-reader-can-read) for notices and confirmations.
