-- Nested task definitions and their sub-owner attempts are durable separately from plan steps.
-- A null attests list means the default selection; an empty array is an explicit empty selection.
-- The way back refuses while the older daemon could lose nested work or replay a fenced start.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from plan_tasks where part_of <> '' or owner_role <> '' or attests is not null or running_kind = 'owner')
--      or exists (select 1 from plan_owner_runs)
--      or exists (select 1 from pending_task_deliveries where owner_run_id <> '')
--      or exists (select 1 from outbox where coalesce(payload->>'ownerRunId', '') <> '') then
--     raise exception 'nested owner work or a fenced owner delivery remains; stop and resolve it before rollback';
--   end if;
-- end $$;
-- drop table if exists plan_owner_runs;
-- alter table pending_task_deliveries drop column if exists owner_run_id;
-- alter table plan_tasks drop constraint if exists plan_tasks_running_kind_check;
-- alter table plan_tasks add constraint plan_tasks_running_kind_check check (running_kind in ('', 'step', 'retro', 'merge'));
-- alter table plan_tasks drop column if exists part_of, drop column if exists owner_role, drop column if exists attests;
-- delete from schema_version where version = 20261215011211;
-- commit;
alter table plan_tasks
  add column part_of text not null default '',
  add column owner_role text not null default '',
  add column attests text[];
alter table plan_tasks drop constraint plan_tasks_running_kind_check;
alter table plan_tasks add constraint plan_tasks_running_kind_check
  check (running_kind in ('', 'step', 'retro', 'merge', 'owner'));
alter table pending_task_deliveries add column owner_run_id text not null default '';

create table plan_owner_runs (
  id uuid not null unique,
  issue text not null,
  generation bigint not null,
  task text not null,
  attempt bigint not null check (attempt > 0),
  claim text not null check (claim <> ''),
  role text not null check (role <> ''),
  started_at timestamptz not null,
  join_plan_version integer not null default 0,
  join_attempt bigint not null default 0,
  join_branch text not null default '',
  join_inputs jsonb not null default '{}',
  join_part_heads jsonb not null default '{}',
  join_done boolean not null default false,
  join_conflicts text[] not null default '{}',
  ended_at timestamptz,
  joined_head text not null default '',
  primary key (issue, generation, task, attempt),
  foreign key (issue, generation, task) references plan_tasks (issue, generation, task) on delete cascade
);
create unique index plan_owner_runs_open_task on plan_owner_runs (issue, generation, task) where ended_at is null;
create unique index plan_owner_runs_open_claim on plan_owner_runs (issue, generation, claim) where ended_at is null;
