-- Run the way back with every daemon stopped. It restores the earlier index predicate, not retired rows or hold streaks.
-- See docs/rollbacks/20261226031330_no_sandbox_check.md.
--
-- begin;
-- do $check$
-- begin
--   if exists (select 1 from outbox where kind = 'supervise' and payload->>'op' = 'end_session' and payload ? 'podUid') then
--     raise exception 'Finish pod-fenced end_session rows before rollback. The earlier daemon cannot read them.';
--   end if;
-- end $check$;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- delete from schema_version where version = 20261226031330;
-- commit;

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
    'wait_due', 'core_point');
