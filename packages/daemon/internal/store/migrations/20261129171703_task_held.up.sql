-- 20261129171703_task_held.up.sql — a task held where it stands, for the reason of its hold, and the
-- start of a task that the open Dispatch children of its issue hold (dispatch://INFRA-4113).
--
-- plan_tasks.state takes held (record.TaskHeld): the task stands at the place it stood, and its
-- release writes it running at the same place (record's HoldTask and ReleaseTask).
-- plan_tasks.hold_reason says why (record.PlanTask.HoldReason): '' the claim of the agent at its
-- running step failed and its owner has not decided, escalated its owner escalated that hold, and
-- children the task waits before its retro for the issues beneath its issue. Only a held task holds
-- a reason (plan_tasks_hold_reason_held_check), so the end of a hold ends its reason, as 0020's
-- trigger ends an issue's. The state check is written again whole, as 20261117034837_issue_plans
-- wrote it, with held added.
--
-- plan_tasks.children_wait_start, children_wait_task and children_wait_reason are the start of the
-- task that the open Dispatch children of its issue hold, where the issue's plan holds several tasks
-- (record.PlanTask.HeldStart, record's SetHeldStart): the phase of that start, one of planning,
-- implementing, testing, reviewing, step and accepting (record.OpenChildHolds,
-- plan_tasks_children_wait_start_check), the task that start gives its worker, and the reason its
-- transition gave, which the return out of awaiting_children names (record.ChildrenWait.Reason);
-- '' for each where the task holds no start. A task and a reason stand only beside a start, and a
-- start holds both (plan_tasks_children_wait_task_check, plan_tasks_children_wait_reason_check).
-- The issue keeps its one wait (issues.children_wait_start and the columns beside it), which the
-- move into awaiting_children writes from its tasks' starts in the same transaction, and which
-- alone holds the start of a plan of one task and of a run with no plan rows, as before.
--
-- Each task the upgrade finds keeps its row, with no hold reason and no start held, but one: the
-- running task of each issue held at the upgrade, at the issue's generation, is written held with
-- the issue's hold reason, an issue's NULL reason being '', the hold of a failed claim. An issue
-- held because its task was stopped (task-stopped) has that task stopped already, and the update
-- leaves it so. An issue that waits on its children at the upgrade keeps its wait on the issue
-- alone, where the release before wrote it, and the workflow reads that wait as before wherever no
-- task of the issue holds a start of its own. It changes no outbox kind.
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack), run
-- with every daemon of the database stopped and before the earlier image is pinned, through psql
-- '<postgres_dsn>' -X -v ON_ERROR_STOP=1: plan_tasks holds the rows of every project that shares the
-- database. It first drops the three columns of a task's held start, hold_reason and the state
-- check, so that no check of this migration refuses the write after them, then writes each held
-- task running again, with no hold reason since the column is gone: the release before knows no
-- such state, and the state check it writes again without held refuses a row that holds it. It then
-- writes that check as 20261117034837 wrote it and deletes this migration's row. It touches no
-- column of issues, so the issue's one wait stands as it stood: an issue in awaiting_children keeps
-- the start its wait holds, which for a plan of several tasks is that of its first task, in task id
-- order, that held one. Each statement runs again with no error, where the columns are gone and
-- where plan_tasks itself is gone (the way back of 20261117034837 drops it), so it runs in each
-- project's session of a rollback past that migration too.
--
-- The release before this one names each column of plan_tasks in every statement it runs (its
-- record's PutPlan, CarryPlan and planTaskColumns) and names no column of plan_tasks this migration
-- adds — hold_reason, children_wait_start, children_wait_task and children_wait_reason — so it
-- boots after the transaction, and with the columns dropped and the row deleted, store.apply runs
-- this file again at the roll forward, which adds the columns again, with no start held on any
-- task, and holds the running task of each issue held then.
-- A task held with its issue reads running beside the issue's own hold after the way back, which the
-- release before reads as it always did.
--
-- begin;
-- alter table if exists plan_tasks drop column if exists children_wait_start,
--   drop column if exists children_wait_task, drop column if exists children_wait_reason;
-- alter table if exists plan_tasks drop column if exists hold_reason;
-- alter table if exists plan_tasks drop constraint if exists plan_tasks_state_check;
-- do $$ begin
--   if to_regclass('plan_tasks') is not null then
--     update plan_tasks set state = 'running' where state = 'held';
--   end if;
-- end $$;
-- alter table if exists plan_tasks add constraint plan_tasks_state_check
--   check (state in ('waiting', 'running', 'done', 'stopped', 'left'));
-- delete from schema_version where version = 20261129171703;
-- commit;
alter table plan_tasks drop constraint if exists plan_tasks_state_check;
alter table plan_tasks add constraint plan_tasks_state_check
  check (state in ('waiting', 'running', 'held', 'done', 'stopped', 'left'));

alter table plan_tasks
  add column hold_reason text not null default ''
    constraint plan_tasks_hold_reason_check check (hold_reason in ('', 'escalated', 'children'));

alter table plan_tasks
  add constraint plan_tasks_hold_reason_held_check check (state = 'held' or hold_reason = '');

alter table plan_tasks
  add column children_wait_start text not null default ''
    constraint plan_tasks_children_wait_start_check
      check (children_wait_start in ('', 'planning', 'implementing', 'testing', 'reviewing', 'step', 'accepting')),
  add column children_wait_task text not null default '',
  add column children_wait_reason text not null default '';

alter table plan_tasks
  add constraint plan_tasks_children_wait_task_check check ((children_wait_start = '') = (children_wait_task = '')),
  add constraint plan_tasks_children_wait_reason_check check ((children_wait_start = '') = (children_wait_reason = ''));

update plan_tasks t set state = 'held', hold_reason = coalesce(i.hold_reason, '')
  from issues i
  where i.key = t.issue and i.generation = t.generation and i.phase = 'held' and t.state = 'running'
    and coalesce(i.hold_reason, '') in ('', 'escalated', 'children');
