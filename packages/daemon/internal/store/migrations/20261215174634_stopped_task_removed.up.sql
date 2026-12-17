-- 20261215174634_stopped_task_removed.up.sql — no task is stopped.
--
-- This release has no stopped task: no owner's stop_task, no stop of a failed step with no step to
-- return to and no stop for a role the deployment lost. To stop an issue's work a person moves it
-- to backlog or takes its legion label off. A stop a release before made was a person's or an
-- owner's decision, and backlog is its form in this release, so each one is carried over as a move
-- of its issue to backlog, once, by the daemon's first boot of this release (workflow's
-- Engine.BacklogStoppedTasks), before any task starts. This migration only clears the state: each
-- task of an issue's current run that a release before stopped (plan_tasks.state stopped) stands
-- back where it stood, running at its act or waiting where it stood at no act, and is recorded in
-- stopped_task_backlogs, which that boot reads and empties. A stopped task of an earlier run of its
-- issue is left (state left): that run is over, and nothing of it starts again.
--
-- The column stopped_reason goes, and the state check no longer admits stopped. The outbox loses
-- each row this release no longer decodes: a supervise row of op step_stop, the stop of a stopped
-- task's step, and a notice or controller notice of kind task-stopped.
--
-- The way back, run with every daemon of the database stopped before the release before starts,
-- restores the column with its default and the state check that admits stopped, which that release
-- names and writes, stops again each task this migration recorded and no boot has moved, drops
-- stopped_task_backlogs, and deletes this migration's version row, so the roll forward runs this
-- file again and records the same tasks. A task a boot already moved to backlog stays where that
-- move left it, a state that release reads; the rows deleted stay deleted, since that release
-- queues them again where it stops a task. Two things it cannot restore: a stopped task of an
-- earlier run stays left, since this migration recorded none, and each task it stops again has
-- the column's default, an empty stopped_reason, so that release names its stop with no reason
-- ("…was stopped: "). A repeated way back is safe. A roll forward after a boot that moved every
-- recorded issue records nothing, since the way back writes the state back only for a task the
-- boot had not reached.
--
-- begin;
-- alter table plan_tasks add column if not exists stopped_reason text not null default '';
-- alter table plan_tasks drop constraint if exists plan_tasks_state_check;
-- alter table plan_tasks add constraint plan_tasks_state_check check (state in ('waiting', 'running', 'held', 'passed', 'done', 'stopped', 'left'));
-- do $$ begin
--   if to_regclass('stopped_task_backlogs') is not null then
--     update plan_tasks t set state = 'stopped' from stopped_task_backlogs b
--       where t.issue = b.issue and t.generation = b.generation and t.task = b.task;
--   end if;
-- end $$;
-- drop table if exists stopped_task_backlogs;
-- delete from outbox where kind = 'controller_notice' and payload->>'kind' = 'stopped-task-backlog';
-- delete from schema_version where version = 20261215174634;
-- commit;
create table stopped_task_backlogs (
  issue text not null,
  generation bigint not null,
  task text not null,
  recorded_at timestamptz not null default now(),
  primary key (issue, generation, task)
);

insert into stopped_task_backlogs (issue, generation, task)
  select t.issue, t.generation, t.task from plan_tasks t join issues i on i.key = t.issue
  where t.state = 'stopped' and t.generation = i.generation;

update plan_tasks t set state = case when t.running_kind = '' then 'waiting' else 'running' end
  from stopped_task_backlogs b where t.issue = b.issue and t.generation = b.generation and t.task = b.task;

update plan_tasks set state = 'left' where state = 'stopped';

alter table plan_tasks drop constraint plan_tasks_state_check;
alter table plan_tasks add constraint plan_tasks_state_check
  check (state in ('waiting', 'running', 'held', 'passed', 'done', 'left'));

alter table plan_tasks drop column stopped_reason;

delete from outbox where kind = 'supervise' and payload->>'op' = 'step_stop';
delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'task-stopped';
