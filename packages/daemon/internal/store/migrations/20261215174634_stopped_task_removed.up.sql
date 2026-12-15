-- 20261215174634_stopped_task_removed.up.sql — no task is stopped.
--
-- This release has no stopped task: no owner's stop_task, no stop of a failed step with no step to
-- return to and no stop for a role the deployment lost. To stop a task's work a person moves its
-- issue to backlog or takes its legion label off. So each task a release before stopped
-- (plan_tasks.state stopped) is held where it stands for a failed claim (state held, hold_reason
-- ''), which a person's todo or a retry releases at the same place: running again at an act,
-- waiting again at no act (record.Store.ReleaseTask). No task runs from it.
--
-- The copy of an issue (issues.phase, held_from, hold_reason) is what the workflow's one function
-- of where an issue stands derives from its tasks (workflow's derivedStanding), and a held task
-- with no running task beside it holds its issue. So each issue whose run generation holds a
-- stopped task and no running task, standing at a phase a hold can be from (issues_held_from_check
-- but done), is held from that phase with no reason, and its hold begins now (issue_holds, as
-- record.Store.MarkHoldBegan writes it). An issue in held keeps its hold; one in done,
-- awaiting_person, awaiting_children or verifying keeps its copy, which no hold can take there,
-- until its next write derives it again. A project moves to this release paused, and its cutover
-- starts each issue again from the work its record holds.
--
-- The column stopped_reason goes, and the state check no longer admits stopped. The outbox loses
-- each row this release no longer decodes: a supervise row of op step_stop, the stop of a stopped
-- task's step, and a notice or controller notice of kind task-stopped.
--
-- The way back, run with every daemon of the database stopped before the release before starts,
-- restores the column with its default and the state check that admits stopped, which that release
-- names and writes, and deletes this migration's version row, so the roll forward runs this file
-- again. The tasks it held stay held, and their issues stay held, a state that release reads; the
-- rows it deleted stay deleted, since that release queues them again where it stops a task. A
-- repeated way back is safe.
--
-- begin;
-- alter table plan_tasks add column if not exists stopped_reason text not null default '';
-- alter table plan_tasks drop constraint if exists plan_tasks_state_check;
-- alter table plan_tasks add constraint plan_tasks_state_check check (state in ('waiting', 'running', 'held', 'passed', 'done', 'stopped', 'left'));
-- delete from schema_version where version = 20261215174634;
-- commit;
with held as (
  update issues i set held_from = i.phase, phase = 'held', hold_reason = null
  where i.phase in ('admitted', 'planning', 'implementing', 'testing', 'reviewing', 'step', 'accepting', 'retro', 'merging')
    and exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation and t.state = 'stopped')
    and not exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation and t.state = 'running')
  returning i.key)
insert into issue_holds (issue, held_at) select key, now() from held
  on conflict (issue) do update set held_at = excluded.held_at;

update plan_tasks set state = 'held', hold_reason = '' where state = 'stopped';

alter table plan_tasks drop constraint plan_tasks_state_check;
alter table plan_tasks add constraint plan_tasks_state_check
  check (state in ('waiting', 'running', 'held', 'passed', 'done', 'left'));

alter table plan_tasks drop column stopped_reason;

delete from outbox where kind = 'supervise' and payload->>'op' = 'step_stop';
delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'task-stopped';
