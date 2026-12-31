-- The records stay for roll-forward. Older outbox readers do not know the task key.
--
-- Before the way back, and before pinning a daemon that serves only one merge per issue, let the
-- active plans with several merging tasks finish, and let the open task retros finish: the earlier
-- daemon cannot resume those plans or serve more than one retro in the same run. After the way
-- back, the database keeps the completed task retro records, and keeps the explicit merges="false"
-- choices as long as the rollback leaves the plan tables; the earlier daemon reads neither. This
-- migration asks for nothing in step 6 of docs/kubernetes/the-ways-back-a-rollback-runs.md: where
-- the rollback drops the plan tables, give the plans again once a later upgrade has started this
-- release's daemons again.
--
-- begin;
-- drop view if exists retro_lifecycles;
-- alter table task_retros drop constraint if exists task_retros_issue_generation_fkey;
-- drop trigger if exists task_retros_tree_fence on task_retros;
-- drop trigger if exists task_retros_truncate_fence on task_retros;
-- delete from outbox o using task_retros t
--   where o.issue = t.issue and t.ended_at is not null and (
--     (o.kind = 'retro_bound' and o.payload->>'generation' = t.generation::text and o.payload->>'task' = t.task)
--     or (o.kind = 'supervise' and o.payload->>'op' = 'start'
--       and o.payload->>'retroRun' = t.generation::text and o.payload->>'planTask' = t.task));
-- update outbox set payload = payload - 'task' where kind = 'retro_bound' and payload ? 'task';
-- alter table task_retros drop column if exists note;
-- delete from schema_version where version = 20261228153500;
-- commit;

create table if not exists task_retros (
  issue text not null,
  generation bigint not null,
  task text not null check (task <> ''),
  tree text not null,
  retro_started_at timestamptz not null,
  opened_at timestamptz not null,
  bound_at timestamptz not null,
  agent text not null check (agent <> ''),
  entry bigint not null check (entry >= 0),
  ended_at timestamptz,
  outcome text not null default '' check (outcome in ('', 'passed', 'stopped')),
  ended_by text not null default '' check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change', 'restart', 'merge_moved')),
  primary key (issue, generation, task),
  check ((ended_at is null) = (outcome = '')),
  check ((ended_at is null) = (ended_by = ''))
);

alter table task_retros add constraint task_retros_issue_generation_fkey
  foreign key (issue, generation) references run_retros (issue, generation) on delete cascade not valid;

create index if not exists task_retros_open_tree on task_retros (tree, bound_at, issue, generation, task)
  where ended_at is null;

create trigger task_retros_tree_fence after insert or update or delete on task_retros
  for each row execute function legion_tree_fence('tree', 'tree');
create trigger task_retros_truncate_fence before truncate on task_retros
  for each statement execute function legion_tree_fence();

create view retro_lifecycles as
select t.issue, t.generation, t.tree, r.started_at, t.retro_started_at, t.opened_at, t.bound_at, t.agent, t.entry,
  t.ended_at, t.outcome, t.ended_by, t.task, false as legacy
from task_retros t left join run_retros r using (issue, generation)
union all
select r.issue, r.generation, r.tree, r.started_at, r.retro_started_at, r.opened_at, r.bound_at, r.agent, r.entry,
  r.ended_at, r.outcome, r.ended_by, coalesce(step.task, sink.task, ''), true
from run_retros r
left join lateral (
  select min(s.task) as task from step_starts s
  where s.issue = r.issue and s.generation = r.generation and s.kind = 'retro'
    and s.started_at <= r.opened_at and (s.claim = r.agent or s.claim = '') and (r.entry = 0 or s.entry = r.entry)
  having count(distinct s.task) = 1
) step on true
left join lateral (
  select min(t.task) as task from plan_tasks t
  where t.issue = r.issue and t.generation = r.generation and not exists (
    select 1 from plan_tasks n where n.issue = t.issue and n.generation = t.generation and t.task = any(n.needs)
  )
  having count(*) = 1
) sink on step.task is null
where r.opened_at is not null;

update outbox o set payload = jsonb_set(o.payload, '{task}', to_jsonb(r.task))
from retro_lifecycles r
where o.kind = 'retro_bound' and o.issue = r.issue and o.payload->>'generation' = r.generation::text
  and r.legacy and r.ended_at is null and r.task <> '' and not (o.payload ? 'task');
