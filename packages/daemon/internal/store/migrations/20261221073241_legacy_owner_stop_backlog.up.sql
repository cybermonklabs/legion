-- Preserve the place of an old stopped task. Only a proven owner stop of current active work
-- becomes a Dispatch backlog move at boot. Automated stops return to the same step; a current
-- deployment that still lacks its role or model records a failed claim start.
-- The way back removes the queue of conversions that boot has not consumed. It cannot restore
-- converted stops: work keeps the place it now has, and Dispatch keeps any backlog move it took.
--
-- begin;
-- update claims set failure_cause = 'launch_refused' where failure_cause = 'role_unavailable';
-- alter table plan_tasks add column if not exists stopped_reason text not null default '';
-- alter table plan_tasks drop constraint if exists plan_tasks_hold_origin_unknown_check;
-- alter table plan_tasks add constraint plan_tasks_hold_origin_unknown_check check (not hold_origin_unknown
--   or (state in ('held', 'stopped') and running_kind = '' and position = 0 and hold_reason <> 'children'));
-- alter table plan_tasks drop constraint if exists plan_tasks_state_check;
-- alter table plan_tasks add constraint plan_tasks_state_check
--   check (state in ('waiting', 'running', 'held', 'passed', 'done', 'stopped', 'left'));
-- drop table if exists stopped_task_backlogs;
-- delete from schema_version where version = 20261221073241;
-- commit;

-- One row for each owner stop the boot converts. The boot deletes a row once its conversion is
-- taken or no longer owed. A conversion Dispatch refuses for good keeps its row: refused_at and
-- refusal record the refusal, and told_at the moment the operator's alert of it went out; a
-- told row is never tried again (internal/daemon's backlogLegacyOwnerStops).
create table stopped_task_backlogs (
  issue text primary key,
  generation bigint not null,
  observed_seq bigint not null,
  stopped_no_earlier_than timestamptz not null,
  write_id uuid not null default gen_random_uuid(),
  refused_at timestamptz,
  refusal text,
  told_at timestamptz,
  constraint stopped_task_backlogs_refusal_check check ((refused_at is null) = (refusal is null)),
  constraint stopped_task_backlogs_told_check check (told_at is null or refused_at is not null)
);

-- stopped_no_earlier_than is a moment no later than the issue's latest owner stop, which the boot
-- reads a person's status move after as one that prevails over the stop. The old stop kept no
-- time of its own: issues.moved_at moves with every later change the daemon applied, a person's
-- todo among them, and issue_holds.held_at is the start of the issue's latest hold, which can be an
-- older hold or a later one. Each stopped task's own times come before its stop: its generation's
-- first plan, and the start of each run the task had in that generation. The latest of them over
-- the issue's owner-stopped tasks is no later than the latest stop.
insert into stopped_task_backlogs (issue, generation, observed_seq, stopped_no_earlier_than)
select i.key, i.generation, i.last_dispatch_seq, coalesce(max(greatest(planned.at, ran.at)), 'epoch')
from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
left join lateral (select min(p.given_at) as at from issue_plans p where p.issue = i.key and p.generation = i.generation) planned on true
left join lateral (select max(s.started_at) as at from step_starts s
  where s.issue = t.issue and s.generation = t.generation and s.task = t.task) ran on true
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
  )
group by i.key, i.generation, i.last_dispatch_seq;

-- The old stop ended the run, not its entry. The usual boot repair opens one continuation
-- for the current place and keeps the entry, whereas reopening the old run would overwrite its
-- published end. Historical generations and tasks that have already left keep their ended rows.
update step_starts s set run = 'uncounted'
from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
where t.state = 'stopped' and t.running_kind <> '' and i.phase <> 'done'
  and s.issue = t.issue and s.generation = t.generation and s.task = t.task
  and s.kind = t.running_kind and s.place = t.position and s.run = 'ended'
  and not exists (
    select 1 from step_starts later where later.issue = s.issue and later.task = s.task
      and later.kind = s.kind and later.place = s.place and later.starts > s.starts
  );

update plan_tasks t set
  state = case when i.phase = 'done' or i.generation <> t.generation then 'left'
               when t.running_kind = '' then 'waiting' else 'running' end,
  hold_origin_unknown = false
from issues i where t.issue = i.key and t.state = 'stopped';

alter table plan_tasks drop constraint plan_tasks_state_check;
alter table plan_tasks add constraint plan_tasks_state_check
  check (state in ('waiting', 'running', 'held', 'passed', 'done', 'left'));
alter table plan_tasks drop constraint plan_tasks_hold_origin_unknown_check;
alter table plan_tasks add constraint plan_tasks_hold_origin_unknown_check check (not hold_origin_unknown
  or (state = 'held' and running_kind = '' and position = 0 and hold_reason <> 'children'));
alter table plan_tasks drop column stopped_reason;

update issues set phase = coalesce(held_from, 'admitted'), held_from = null, hold_reason = null
where phase = 'held' and hold_reason = 'task-stopped';

delete from outbox where kind = 'supervise' and payload->>'op' = 'step_stop';
delete from outbox where kind in ('notice', 'controller_notice') and payload->>'kind' = 'task-stopped';
