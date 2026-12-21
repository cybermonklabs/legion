-- Preserve the place of an old stopped task. Only a proven owner stop of current active work
-- becomes a Dispatch backlog move at boot. Automated stops return to the same step; a current
-- deployment that still lacks its role or model records a failed claim start.
-- The way back removes the queue of conversions that boot has not consumed. It cannot restore
-- converted stops: work keeps the place it now has, and Dispatch keeps any backlog move it took.
-- begin;
-- alter table plan_tasks drop constraint if exists plan_tasks_state_check;
-- alter table plan_tasks add constraint plan_tasks_state_check
--   check (state in ('waiting', 'running', 'held', 'passed', 'done', 'stopped', 'left'));
-- drop table if exists stopped_task_backlogs;
-- delete from schema_version where version = 20261221073241;
-- commit;

create table stopped_task_backlogs (
  issue text primary key,
  generation bigint not null,
  observed_seq bigint not null,
  write_id uuid not null default gen_random_uuid()
);

insert into stopped_task_backlogs (issue, generation, observed_seq)
select distinct i.key, i.generation, i.last_dispatch_seq
from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
where i.status not in ('backlog', 'done', 'icebox', 'triage') and i.phase <> 'done'
  and t.state = 'stopped'
  and (
    t.stopped_reason = 'task ' || t.task || ' of ' || i.key || ' was stopped by its owner'
    or exists (
      select 1
      from unnest(array['admitted', 'planning', 'implementing', 'testing', 'reviewing',
        'accepting', 'step', 'retro', 'merging']) as started(phase)
      where t.stopped_reason = 'task ' || t.task || ' of ' || i.key
        || ' was stopped by its owner, which ends the wait of its start of '
        || started.phase || ' on the open Dispatch children of ' || i.key || ' and starts no other task in its place'
    )
  );

update plan_tasks t set
  state = case when i.phase = 'done' or i.generation <> t.generation then 'left'
               when t.running_kind = '' then 'waiting' else 'running' end,
  hold_origin_unknown = false,
  stopped_reason = ''
from issues i where t.issue = i.key and t.state = 'stopped';

update plan_tasks set state = 'left', hold_origin_unknown = false where state = 'stopped';

alter table plan_tasks drop constraint plan_tasks_state_check;
alter table plan_tasks add constraint plan_tasks_state_check
  check (state in ('waiting', 'running', 'held', 'passed', 'done', 'left'));

update issues set phase = coalesce(held_from, 'admitted'), held_from = null, hold_reason = null
where phase = 'held' and hold_reason = 'task-stopped';

delete from outbox where kind = 'supervise' and payload->>'op' = 'step_stop';
delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'task-stopped';
