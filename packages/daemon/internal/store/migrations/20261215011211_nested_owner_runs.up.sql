-- Nested task definitions and their sub-owner attempts are durable separately from plan steps.
-- A null attests list means the default selection; an empty array is an explicit empty selection.
-- The way back refuses while the older daemon could lose nested work or replay a fenced start.
--
-- begin;
-- do $$ declare has_work boolean; begin
--   if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'plan_tasks' and column_name = 'part_of') then
--     execute 'select exists (select 1 from plan_tasks where part_of <> '''' or owner_role <> '''' or attests is not null or running_kind = ''owner'')' into has_work;
--     if has_work then raise exception 'nested tasks remain; resolve them before rollback'; end if;
--   end if;
--   if to_regclass('plan_owner_runs') is not null then
--     execute 'select exists (select 1 from plan_owner_runs)' into has_work;
--     if has_work then raise exception 'owner runs remain; resolve them before rollback'; end if;
--   end if;
--   if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'pending_task_deliveries' and column_name = 'owner_run_id') then
--     execute 'select exists (select 1 from pending_task_deliveries where owner_run_id <> '''')' into has_work;
--     if has_work then raise exception 'owner delivery remains; resolve it before rollback'; end if;
--   end if;
--   if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'claims' and column_name = 'start_owner_run_id') then
--     execute 'select exists (select 1 from claims where start_owner_run_id <> '''')' into has_work;
--     if has_work then raise exception 'owner launch remains; resolve it before rollback'; end if;
--   end if;
--   if exists (select 1 from claims where role = 'sub-owner') or exists (select 1 from issue_releases where role = 'sub-owner') then
--     raise exception 'sub-owner claims or releases remain; resolve them before rollback';
--   end if;
--   if exists (select 1 from outbox where kind in ('owner_join', 'owner_merge_prepare', 'owner_pull_request_open') or coalesce(payload->>'ownerRunId', '') <> '') then
--     raise exception 'owner outbox work remains; resolve it before rollback';
--   end if;
-- end $$;
-- drop table if exists plan_owner_runs;
-- alter table pending_task_deliveries drop column if exists owner_run_id;
-- alter table claims drop column if exists start_owner_run_id;
-- alter table claims drop constraint if exists claims_role_check;
-- alter table claims add constraint claims_role_check check (role = 'controller' or (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'sub-owner'));
-- alter table issue_releases drop constraint if exists issue_releases_role_check;
-- alter table issue_releases add constraint issue_releases_role_check check ((kind = 'idle' and role ~ '^[a-z][a-z0-9-]{0,31}$' and role not in ('controller', 'sub-owner')) or (kind = 'unowned' and role = ''));
-- alter table plan_tasks drop constraint if exists plan_tasks_running_kind_check;
-- alter table plan_tasks add constraint plan_tasks_running_kind_check check (running_kind in ('', 'step', 'retro', 'merge'));
-- alter table plan_tasks drop column if exists part_of, drop column if exists owner_role, drop column if exists attests;
-- drop index if exists outbox_project_kind_due;
-- create index outbox_project_kind_due on outbox (project, kind, next_at)
--   where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release', 'close_tree',
--     'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed', 'issue_branch',
--     'task_branch', 'task_pull_requests_close', 'task_copy_remove', 'check_wake', 'check_look',
--     'check_bound', 'retro_bound', 'wait_due');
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
alter table claims add column start_owner_run_id text not null default '';
alter table claims drop constraint claims_role_check;
alter table claims add constraint claims_role_check check (role = 'controller' or role ~ '^[a-z][a-z0-9-]{0,31}$');
alter table issue_releases drop constraint issue_releases_role_check;
alter table issue_releases add constraint issue_releases_role_check check ((kind = 'idle' and role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller') or (kind = 'unowned' and role = ''));
drop index outbox_project_kind_due;
create index outbox_project_kind_due on outbox (project, kind, next_at)
  where kind in ('supervise', 'issue_suspend', 'issue_bundle', 'issue_release', 'close_tree',
    'workspace_remove', 'gate_seed', 'pending_basis_seed', 'reparent_seed', 'issue_branch',
    'task_branch', 'task_pull_requests_close', 'task_copy_remove', 'check_wake', 'check_look',
    'check_bound', 'retro_bound', 'wait_due', 'owner_join', 'owner_merge_prepare', 'owner_pull_request_open');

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
  join_prefix text not null default '',
  join_inputs jsonb not null default '{}',
  join_part_heads jsonb not null default '{}',
  join_attestation_heads jsonb not null default '{}',
  join_basis jsonb not null default '{}',
  join_done boolean not null default false,
  reported boolean not null default false,
  report_join_attempt bigint not null default 0,
  report_verdict text not null default '',
  report_summary text not null default '',
  join_conflicts text[] not null default '{}',
  ended_at timestamptz,
  joined_head text not null default '',
  prepared_head text not null default '',
  primary key (issue, generation, task, attempt),
  foreign key (issue, generation, task) references plan_tasks (issue, generation, task) on delete cascade
);
create unique index plan_owner_runs_open_task on plan_owner_runs (issue, generation, task) where ended_at is null;
create unique index plan_owner_runs_open_claim on plan_owner_runs (issue, generation, claim) where ended_at is null;
