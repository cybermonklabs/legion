-- 20261225062522_engine_timer_notices_dropped.up.sql — delete the queued notices of kinds this daemon
-- no longer has and every queued check_look and retro_bound row, and take the tick keys it no longer
-- has off queued ticks: the outbox decodes strictly. outbox_project_kind_due loses the kinds
-- check_look and retro_bound, as record's projectKindDueKinds does. run_retros required a bound_at
-- beside every opened_at; a retro that no clock ends has none, so that check goes, and ended_by
-- names the ends record.RetroEndCause names: a retro that ended at its bound reads as ended with
-- its agent gone, which is the end the daemon now records. The check was last written by
-- 20261221020000_retro_end_causes, whose list the way back puts back.
--
-- The way back puts back the predicate of outbox_project_kind_due and the run_retros checks, and
-- forgets this version. A retro this release opened has no bound_at, and a NOT VALID check still
-- refuses every later update of that row, so the way back first gives those rows a stand-in bound_at
-- (not the bound the run was given: it had none) before it adds the check back; without that the
-- previous release cannot end or touch them, and its EndedHow dereferences a nil bound_at on an
-- agent_gone row. Stop the daemons first. The rows this deleted do not come back, so a look open at
-- the rollback ends on its report, its role's failed claim or a held start, never at two hours, and
-- a retro open at the rollback ends on its report, its agent's failed claim or its cancellation,
-- never at a day.
--
-- begin;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- update run_retros set bound_at = coalesce(ended_at, opened_at) where opened_at is not null and bound_at is null;
-- alter table run_retros add constraint run_retros_check check ((opened_at is null) = (bound_at is null));
-- update run_retros set ended_by='bound' where ended_by='agent_gone';
-- alter table run_retros drop constraint run_retros_ended_by_check;
-- alter table run_retros add constraint run_retros_ended_by_check
--   check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change', 'restart', 'merge_moved'));
-- delete from schema_version where version=20261225062522;
-- commit;
delete from outbox where kind in ('notice', 'controller_notice')
  and payload->>'kind' in ('design-gate-overdue', 'tree-stalled');
alter table run_retros drop constraint run_retros_check;
alter table run_retros drop constraint run_retros_ended_by_check;
update run_retros set ended_by = 'agent_gone' where ended_by = 'bound';
alter table run_retros add constraint run_retros_ended_by_check check (ended_by in
  ('', 'report', 'agent_gone', 'todo', 'return', 'restart', 'merge_moved', 'next_change'));
delete from outbox where kind in ('check_look', 'retro_bound');
update outbox set payload = payload - 'silent' - 'stalledMerges'
  where kind = 'controller_notice' and payload->>'kind' = 'tick'
    and (payload ? 'silent' or payload ? 'stalledMerges');

drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_attestation_read', 'check_wake', 'check_bound',
    'wait_due', 'core_point');
