-- 20261228080302_engine_timer_notices_dropped.up.sql — delete every queued check_look and retro_bound
-- row: the outbox decodes strictly, and this daemon has neither kind. A production check's look ends at
-- its agent's report, a failure of its agent's claim, a held start or the check's close, never at two
-- hours; a retro ends at its report, its agent's claim failing or the issue moving, never at a day.
-- outbox_project_kind_due loses the kinds check_look and retro_bound, as record's projectKindDueKinds
-- does. run_retros required a bound_at beside every opened_at, and task_retros a bound_at on every row;
-- a retro that no clock ends has none, so run_retros loses that check and task_retros.bound_at may be
-- null, and task_retros_open_tree no longer orders by it. ended_by of both tables names the ends
-- record.RetroEndCause names: a retro that ended at its bound reads as ended with its agent gone, which
-- is the end the daemon now records. run_retros' check was last written by 20261221020000_retro_end_causes
-- and task_retros' by 20261224173806_task_retros, whose lists the way back puts back.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends this
-- header, its last paragraph (migrations.WayBack). It puts back the predicate of outbox_project_kind_due,
-- the run_retros and task_retros checks and task_retros_open_tree, and deletes this migration's version
-- row, so a roll forward runs this file again. A retro this release opened has no bound_at, and the
-- release before reads one on every opened retro, so the way back first gives those rows a stand-in
-- bound_at (not the bound the run was given: it had none) before it adds the checks back; without that
-- the release before cannot end or touch them, and its EndedHow dereferences a nil bound_at on an
-- agent_gone row. Stop the daemons first. The rows this deleted do not come back, so a look open at the
-- rollback ends on its report, its role's failed claim or a held start, never at two hours, and a retro
-- open at the rollback ends on its report, its agent's failed claim or its cancellation, never at a day.
-- Each statement runs again with no error.
--
-- begin;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle',
--     'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
--     'task_attestation_read', 'check_wake', 'check_look', 'check_bound', 'retro_bound',
--     'wait_due', 'core_point');
-- update run_retros set bound_at = coalesce(ended_at, opened_at) where opened_at is not null and bound_at is null;
-- alter table run_retros drop constraint if exists run_retros_check;
-- alter table run_retros add constraint run_retros_check check ((opened_at is null) = (bound_at is null));
-- alter table run_retros drop constraint if exists run_retros_ended_by_check;
-- update run_retros set ended_by = 'bound' where ended_by = 'agent_gone';
-- alter table run_retros add constraint run_retros_ended_by_check
--   check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change', 'restart', 'merge_moved'));
-- update task_retros set bound_at = coalesce(ended_at, opened_at) where bound_at is null;
-- alter table task_retros alter column bound_at set not null;
-- alter table task_retros drop constraint if exists task_retros_ended_by_check;
-- update task_retros set ended_by = 'bound' where ended_by = 'agent_gone';
-- alter table task_retros add constraint task_retros_ended_by_check
--   check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change', 'restart', 'merge_moved'));
-- drop index if exists task_retros_open_tree;
-- create index task_retros_open_tree on task_retros (tree, bound_at, issue, generation, task)
--   where ended_at is null;
-- delete from schema_version where version = 20261228080302;
-- commit;
delete from outbox where kind in ('check_look', 'retro_bound');

alter table run_retros drop constraint if exists run_retros_check;
alter table run_retros drop constraint if exists run_retros_ended_by_check;
update run_retros set ended_by = 'agent_gone' where ended_by = 'bound';
alter table run_retros add constraint run_retros_ended_by_check
  check (ended_by in ('', 'report', 'agent_gone', 'todo', 'return', 'next_change', 'restart', 'merge_moved'));

alter table task_retros alter column bound_at drop not null;
alter table task_retros drop constraint if exists task_retros_ended_by_check;
update task_retros set ended_by = 'agent_gone' where ended_by = 'bound';
alter table task_retros add constraint task_retros_ended_by_check
  check (ended_by in ('', 'report', 'agent_gone', 'todo', 'return', 'next_change', 'restart', 'merge_moved'));
drop index if exists task_retros_open_tree;
create index task_retros_open_tree on task_retros (tree, issue, generation, task)
  where ended_at is null;

drop index if exists outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle',
    'linger_close', 'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed',
    'task_attestation_read', 'check_wake', 'check_bound',
    'wait_due', 'core_point');
