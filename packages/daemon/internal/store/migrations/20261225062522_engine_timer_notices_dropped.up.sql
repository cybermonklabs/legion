-- 20261225062522_engine_timer_notices_dropped.up.sql — delete the queued notices of kinds this daemon
-- no longer has and every queued check_look row, and take the tick keys it no longer has off queued
-- ticks: the outbox decodes strictly. outbox_project_kind_due loses the kind check_look, as
-- record's projectKindDueKinds does.
--
-- The way back puts back the predicate of outbox_project_kind_due and forgets this version. Stop the
-- daemons first. The rows this deleted do not come back, so a look open at the rollback ends on its
-- report, its role's failed claim or a held start, never at two hours.
--
-- begin;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- delete from schema_version where version=20261225062522;
-- commit;
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('design-gate-overdue', 'tree-stalled');
delete from outbox where kind = 'check_look';
update outbox set payload = payload - 'silent' - 'stalledMerges'
  where kind = 'controller_notice' and payload->>'kind' = 'tick'
    and (payload ? 'silent' or payload ? 'stalledMerges');

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_attestation_read', 'check_wake', 'check_bound', 'retro_bound',
    'wait_due', 'core_point');
