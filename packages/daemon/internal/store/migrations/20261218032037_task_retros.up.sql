-- 20261218032037_task_retros.up.sql — a retro of its own for each task that merges by itself
-- (INFRA-3570's R13, Main's decision of 2026-12-18): a plan's tasks that merge by themselves each
-- walk to their own retro and their own merge, so the retro of no phase, beside a merge or after a
-- close, is a task's, not the run's.
--
-- task_retros is record.TaskRetro: one row for each issue, run (its generation) and task whose
-- retro step started. task is the plan task whose retro it is, plan.DefaultTask ('default') for a
-- run with no plan rows. retro_started_at is when that task's retro step first started; the rest is
-- the retro of no phase Legion opened on it, as run_retros held it for the run: opened_at, bound_at,
-- agent, entry, ended_at, outcome and ended_by, with the same checks. Its key names its run row,
-- which a delete of the run takes with it. task_retros_open_tree is the open retros of a tree by
-- bound (record.Postgres.OpenRetrosOfTree), which the linger, the pod gate and the root architect's
-- wake read.
--
-- run_retros keeps the run's own facts: its tree, its start, the line it walks and its rules. The
-- retro columns leave it: each run row whose retro started gives its retro to the task of its run
-- that merges, the first in task id order of the run's plan tasks that say they merge or that no
-- task needs, 'default' for a run with no plan rows. A run of a release before this one holds one
-- task that merges, so no retro is given to the wrong task. A retro_bound row names its task from
-- now on (record.RetroBound.Task); a row with none, written before this migration, is the retro of
-- the run's one task that merges, as the executor reads it.
--
-- There is no down file: migrations here are forward-only. The way back is the one transaction that
-- closes this header, its last paragraph (migrations.WayBack), run with every daemon of the
-- database stopped and before the release before starts. It adds the retro columns to run_retros
-- again and gives each run the retro of one of its tasks: the open one where one is open, else the
-- one opened last, else the one started first, so a run of one retro keeps it whole. A run with
-- several retros keeps one: the others are lost, and their agents' next completions are refused as
-- of no open retro. Its constraint names are the ones Postgres gave them first, which the release
-- before's migrations name. It drops task_retros, takes the task out of each queued retro_bound row,
-- and deletes the row schema_version records for this migration, so store.apply runs this file again
-- at the roll-forward. It runs twice with no error.
--
-- begin;
-- alter table run_retros add column if not exists retro_started_at timestamptz,
--   add column if not exists opened_at timestamptz,
--   add column if not exists bound_at timestamptz,
--   add column if not exists agent text not null default '',
--   add column if not exists entry bigint not null default 0,
--   add column if not exists ended_at timestamptz,
--   add column if not exists outcome text not null default '',
--   add column if not exists ended_by text not null default '';
-- do $$ begin
--   if to_regclass('task_retros') is not null then
--     update run_retros r set retro_started_at = t.retro_started_at, opened_at = t.opened_at, bound_at = t.bound_at,
--       agent = t.agent, entry = t.entry, ended_at = t.ended_at, outcome = t.outcome, ended_by = t.ended_by
--     from (select distinct on (issue, generation) * from task_retros
--       order by issue, generation, (opened_at is not null and ended_at is null) desc, opened_at desc nulls last, retro_started_at) t
--     where t.issue = r.issue and t.generation = r.generation;
--   end if;
-- end $$;
-- alter table run_retros drop constraint if exists run_retros_entry_check;
-- alter table run_retros add constraint run_retros_entry_check check (entry >= 0);
-- alter table run_retros drop constraint if exists run_retros_outcome_check;
-- alter table run_retros add constraint run_retros_outcome_check check (outcome in ('', 'passed', 'stopped'));
-- alter table run_retros drop constraint if exists run_retros_ended_by_check;
-- alter table run_retros add constraint run_retros_ended_by_check
--   check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change'));
-- alter table run_retros drop constraint if exists run_retros_check;
-- alter table run_retros add constraint run_retros_check check ((opened_at is null) = (bound_at is null));
-- alter table run_retros drop constraint if exists run_retros_check1;
-- alter table run_retros add constraint run_retros_check1 check ((opened_at is null) = (agent = ''));
-- alter table run_retros drop constraint if exists run_retros_check2;
-- alter table run_retros add constraint run_retros_check2 check (opened_at is null or retro_started_at is not null);
-- alter table run_retros drop constraint if exists run_retros_check3;
-- alter table run_retros add constraint run_retros_check3 check (entry = 0 or opened_at is not null);
-- alter table run_retros drop constraint if exists run_retros_check4;
-- alter table run_retros add constraint run_retros_check4 check ((ended_at is null) = (outcome = ''));
-- alter table run_retros drop constraint if exists run_retros_check5;
-- alter table run_retros add constraint run_retros_check5 check ((ended_at is null) = (ended_by = ''));
-- alter table run_retros drop constraint if exists run_retros_check6;
-- alter table run_retros add constraint run_retros_check6 check (ended_at is null or opened_at is not null);
-- create index if not exists run_retros_open_tree on run_retros (tree, bound_at, issue)
--   where opened_at is not null and ended_at is null;
-- drop table if exists task_retros;
-- update outbox set payload = payload - 'task' where kind = 'retro_bound' and payload ? 'task';
-- delete from schema_version where version = 20261218032037;
-- commit;
create table task_retros (
  issue text not null,
  generation bigint not null check (generation >= 1),
  task text not null,
  tree text not null,
  retro_started_at timestamptz not null,
  opened_at timestamptz,
  bound_at timestamptz,
  agent text not null default '',
  entry bigint not null default 0 check (entry >= 0),
  ended_at timestamptz,
  outcome text not null default '' check (outcome in ('', 'passed', 'stopped')),
  ended_by text not null default '' check (ended_by in ('', 'report', 'bound', 'todo', 'return', 'next_change')),
  primary key (issue, generation, task),
  foreign key (issue, generation) references run_retros (issue, generation) on delete cascade,
  check ((opened_at is null) = (bound_at is null)),
  check ((opened_at is null) = (agent = '')),
  check (entry = 0 or opened_at is not null),
  check ((ended_at is null) = (outcome = '')),
  check ((ended_at is null) = (ended_by = '')),
  check (ended_at is null or opened_at is not null)
);

create index task_retros_open_tree on task_retros (tree, bound_at, issue)
  where opened_at is not null and ended_at is null;

insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, entry,
  ended_at, outcome, ended_by)
select r.issue, r.generation,
  coalesce((select min(t.task) from plan_tasks t
    where t.issue = r.issue and t.generation = r.generation
      and (t.merges or not exists (select 1 from plan_tasks u
        where u.issue = t.issue and u.generation = t.generation and t.task = any(u.needs)))), 'default'),
  r.tree, r.retro_started_at, r.opened_at, r.bound_at, r.agent, r.entry, r.ended_at, r.outcome, r.ended_by
from run_retros r
where r.retro_started_at is not null;

drop index run_retros_open_tree;
alter table run_retros drop column retro_started_at, drop column opened_at, drop column bound_at, drop column agent,
  drop column entry, drop column ended_at, drop column outcome, drop column ended_by;
