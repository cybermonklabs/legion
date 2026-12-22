-- A run's start and workflow mode belong to the issue's generation; a retro belongs to a task
-- of that generation. Prefer the recorded retro step when attributing a legacy row. Otherwise
-- use the sole task that the old release could give its retro to. An ambiguous legacy row has
-- an empty task, never the ID of an arbitrary sibling.
--
-- The old reader can serve one open retro per generation. Do not roll back across an open retro
-- that shares its generation with another, or one whose task cannot be attributed. Historic
-- generations with several ended retros keep their separate records across a rollback. The old
-- reader gets only the earliest retro start for those generations, so it owes no replacement.
--
-- begin;
-- do $$ begin
--   if to_regclass('task_retros') is not null and not exists
--       (select 1 from pg_attribute where attrelid = to_regclass('run_retros') and attname = 'retro_started_at' and not attisdropped) then
--     if exists (select 1 from task_retros group by issue, generation
--         having bool_or(opened_at is not null and ended_at is null)
--            and (count(*) > 1 or bool_or(task = ''))) then
--       raise exception 'Finish the open retros of issues that have several retros in one generation or an unattributed retro before rolling back.';
--     end if;
--     alter table run_retros
--       add column retro_started_at timestamptz, add column opened_at timestamptz, add column bound_at timestamptz,
--       add column agent text not null default '', add column entry bigint not null default 0 check (entry >= 0),
--       add column ended_at timestamptz, add column outcome text not null default '' check (outcome in ('', 'passed', 'stopped')),
--       add column ended_by text not null default '' check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change', 'restart', 'merge_moved')),
--       add check ((opened_at is null) = (bound_at is null)), add check ((opened_at is null) = (agent = '')),
--       add check (opened_at is null or retro_started_at is not null), add check (opened_at is not null or entry = 0),
--       add check ((ended_at is null) = (outcome = '')), add check ((ended_at is null) = (ended_by = '')),
--       add check (ended_at is null or opened_at is not null);
--     with starts as (select issue, generation, min(retro_started_at) as started, count(*) as n
--         from task_retros group by issue, generation)
--     update run_retros r set retro_started_at = s.started,
--         opened_at = t.opened_at, bound_at = t.bound_at, agent = coalesce(t.agent, ''), entry = coalesce(t.entry, 0),
--         ended_at = t.ended_at, outcome = coalesce(t.outcome, ''), ended_by = coalesce(t.ended_by, '')
--       from starts s left join task_retros t on s.n = 1 and t.issue = s.issue and t.generation = s.generation
--       where r.issue = s.issue and r.generation = s.generation;
--     create index run_retros_open_tree on run_retros (tree, bound_at, issue) where opened_at is not null and ended_at is null;
--     delete from task_retros t where not exists (select 1 from task_retros sibling
--         where sibling.issue = t.issue and sibling.generation = t.generation and sibling.task <> t.task);
--     if not exists (select 1 from task_retros) then drop table task_retros; end if;
--   end if;
-- end $$;
-- alter table claims drop column if exists serving_retro_task;
-- update outbox set payload = payload - 'task' where kind = 'retro_bound' and payload ? 'task';
-- delete from schema_version where version = 20261222033750;
-- commit;
create table if not exists task_retros (
  issue text not null,
  generation bigint not null,
  task text not null,
  tree text not null,
  retro_started_at timestamptz not null,
  opened_at timestamptz,
  bound_at timestamptz,
  agent text not null default '',
  entry bigint not null default 0 check (entry >= 0),
  ended_at timestamptz,
  outcome text not null default '' check (outcome in ('', 'passed', 'stopped')),
  ended_by text not null default '' check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change', 'restart', 'merge_moved')),
  primary key (issue, generation, task),
  foreign key (issue, generation) references run_retros (issue, generation) on delete cascade,
  check ((opened_at is null) = (bound_at is null)),
  check ((opened_at is null) = (agent = '')),
  check (opened_at is not null or entry = 0),
  check ((ended_at is null) = (outcome = '')),
  check ((ended_at is null) = (ended_by = '')),
  check (ended_at is null or opened_at is not null)
);
create index if not exists task_retros_open_tree on task_retros (tree, bound_at, issue, generation, task)
  where opened_at is not null and ended_at is null;

insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by)
select r.issue, r.generation, coalesce(ran.task, sink.task, case when not exists (
    select 1 from plan_tasks t where t.issue = r.issue and t.generation = r.generation
  ) then 'default' else '' end), r.tree,
  r.retro_started_at, r.opened_at, r.bound_at, r.agent, r.entry, r.ended_at, r.outcome, r.ended_by
from run_retros r
left join lateral (
  select min(s.task) as task from step_starts s
  where s.issue = r.issue and s.generation = r.generation and s.kind = 'retro'
    and (r.agent = '' or s.claim = r.agent) and (r.entry = 0 or s.entry = r.entry)
  having count(distinct s.task) = 1
) ran on true
left join lateral (
  select min(t.task) as task from plan_tasks t
  where t.issue = r.issue and t.generation = r.generation and not exists (
    select 1 from plan_tasks other where other.issue = t.issue and other.generation = t.generation
      and t.task = any(other.needs))
  having count(*) = 1
) sink on ran.task is null
where r.retro_started_at is not null
  and not exists (select 1 from task_retros t where t.issue = r.issue and t.generation = r.generation)
on conflict do nothing;

alter table claims add column serving_retro_task text not null default '';

update claims c set serving_retro_task = r.task
from (select issue, generation, agent, min(task) as task
      from task_retros where agent <> '' group by issue, generation, agent having count(*) = 1) r
where c.issue = r.issue and c.serving_retro_run = r.generation and c.token = r.agent;

update pending_task_deliveries p set plan_task = r.task
from claims c join task_retros r on r.issue = c.issue and r.agent = c.token
where p.claim_token = c.token and p.retro_run = r.generation and p.plan_task = '' and r.task <> '';

update outbox o set payload = jsonb_set(o.payload, '{task}', to_jsonb(r.task))
from task_retros r
where o.kind = 'retro_bound' and o.issue = r.issue and o.payload->>'generation' = r.generation::text
  and r.opened_at is not null and r.ended_at is null and not (o.payload ? 'task')
  and not exists (select 1 from task_retros other where other.issue = r.issue and other.generation = r.generation
      and other.task <> r.task and other.opened_at is not null and other.ended_at is null);

alter table run_retros drop column retro_started_at, drop column opened_at, drop column bound_at,
  drop column agent, drop column entry, drop column ended_at, drop column outcome, drop column ended_by;
