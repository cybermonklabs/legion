# Rolling back the release that adds the request kind, the merge read kind and the never-merged column

This release's migration `20261201223438_merged_new_work.up.sql` adds the kind `request` to the table `defects`, the outbox kind `merge_read`, and the column `issues.never_merged_confirmed`.
A request is a request for new work on a closed issue whose work merged, and a merge read reads whether such an issue's work merged where the record shows no merge that proves it.
A `merge-unread` notice tells of a merge read that ended unread or stopped, so a person decides what the read could not.
The column says that a person confirmed that the issue's work never merged.
An earlier release knows none of the three, and it decodes an outbox row strictly (`DisallowUnknownFields` in `record/outbox.go`).

On a database the task copies' release of dispatch://INFRA-4113 migrated — one that recorded `20261202072600_task_copies` — run the way back in the header of `20261202072600_task_copies.up.sql`, the last paragraph of that header, first, since it stands above this one: it deletes each queued `task_branch` row, which the list the block below puts back would refuse, and writes the outbox's kind check again as this migration wrote it.
At the rollback, with every project's daemon on that database stopped and before the earlier image is pinned, run the way back below; a rollback past the done-by-checks release too runs it before the two blocks of [Rolling back the release that closes an issue when its checks pass](rolling-back-the-release-that-closes-an-issue-when-its-checks-pass.md).
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It is one transaction.
It first prints three lists that a person keeps, as three `NOTICE`s: each open request with its issue, id, asker and text, each issue whose merge read was pending with its asker and request, and each issue whose confirmation no `todo` took.
An issue of the second list is closed and Dispatch shows it `todo`, so the earlier release would run its whole tree again: set each to `backlog` before the earlier release starts.
psql writes a notice to its standard error, so keep that stream, as block A of that section says.

This release writes none of the three: it records no request, queues no merge read and writes no confirmation.
So on a database that only this release ran, each list prints `[]`, and the block deletes no request, merge read or notice, so the way back costs nothing.

The block then deletes the `merge_read` rows, the notices and controller notices of the kind `merge-unread`, and the requests, which the earlier release cannot read.
It puts back the two kind checks as `20261201223437_done_by_checks` wrote them, drops the column, and deletes the migration's version row, so the roll forward's `Migrate` applies the file again.
The open-request notice, the delete of the requests and the restore of the two kind checks run only while `schema_version` still names `20261201223437`.
So the way back is correct whether it runs before the done-by-checks blocks or after them: after block B has dropped the `defects` table and taken that version row, those guarded statements are skipped, while the `merge_read` rows, the `merge-unread` notices, the column and this migration's version row go either way.

```sql
begin;
do $$ begin
  if exists (select 1 from schema_version where version = 20261201223437) then
    raise notice 'open requests: %', (select coalesce(json_agg(listed), '[]') from (select issue, id, role, text from defects where kind = 'request' and merged_at is null and withdrawn_at is null order by issue, id) listed);
  else
    raise notice 'open requests: []';
  end if;
  raise notice 'pending merge reads: %', (select coalesce(json_agg(listed), '[]') from (select issue, payload->>'requester' as requester, payload->>'request' as request from outbox where kind = 'merge_read' order by issue, id) listed);
  if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'issues' and column_name = 'never_merged_confirmed') then
    raise notice 'unconsumed never-merged confirmations: %', (select coalesce(json_agg(key order by key), '[]') from issues where never_merged_confirmed);
  else
    raise notice 'unconsumed never-merged confirmations: []';
  end if;
end $$;
delete from outbox where kind = 'merge_read';
delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'merge-unread';
do $$ begin
  if exists (select 1 from schema_version where version = 20261201223437) then
    delete from defects where kind = 'request';
    alter table defects drop constraint if exists defects_kind_check;
    alter table defects add constraint defects_kind_check check (kind in ('check', 'production', 'defect'));
    alter table outbox drop constraint if exists outbox_kind_check;
    alter table outbox add constraint outbox_kind_check check (kind in ('dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed', 'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake', 'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release', 'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask', 'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record', 'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed', 'state_change', 'state_admission', 'state_boot', 'retro_bound', 'project_controller_publish', 'close_read', 'close_wait_publish'));
  end if;
end $$;
alter table issues drop column if exists never_merged_confirmed;
delete from schema_version where version = 20261201223438;
commit;
```

The header of `20261201223438_merged_new_work.up.sql` carries this same block.
