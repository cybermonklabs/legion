-- 20261221082259_fixed_task_branches.up.sql — replace numbered branch allocations with fixed task names.
--
-- begin;
-- update outbox set payload = payload - 'allocation' where kind = 'task_branch' and payload ? 'allocation';
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'task-ref-kept';
-- delete from processed_events where source in ('task-ref-kept', 'task-ref-kept-open-pull', 'task-ref-retention');
-- drop table if exists plan_task_removals;
-- alter table cleared_pull_requests drop column if exists retired_task;
-- drop table if exists task_ref_merges;
-- drop table if exists task_ref_starts;
-- alter table plan_tasks drop column if exists readded_refs;
-- alter table plan_tasks drop column if exists branch_allocation;
-- drop sequence if exists task_branch_allocation;
-- alter table plan_branches add column if not exists one_task boolean not null default false;
-- do $restore$
-- begin
--   if to_regclass('plan_branches_one_task') is not null then
--     update plan_branches b set one_task = true from plan_branches_one_task old
--       where (b.issue, b.generation, b.branch) = (old.issue, old.generation, old.branch);
--   end if;
-- end $restore$;
-- drop table if exists plan_branches_one_task;
-- delete from schema_version where version = 20261221082259;
-- commit;
create table plan_branches_one_task (
    issue text not null,
    generation bigint not null,
    branch text not null,
    primary key (issue, generation, branch)
);
insert into plan_branches_one_task (issue, generation, branch)
    select issue, generation, branch from plan_branches where one_task;
alter table plan_branches drop column one_task;

create sequence task_branch_allocation;
alter table plan_tasks add column branch_allocation bigint not null default 0;
alter table plan_tasks add column readded_refs jsonb;

create table plan_task_removals (
    issue text not null,
    generation bigint not null,
    task text not null,
    version integer not null,
    branch text not null,
    head text not null,
    started boolean not null,
    run_steps integer[] not null,
    pull_requests integer[] not null,
    primary key (issue, task, generation, version)
);

create table task_ref_starts (
    allocation bigint not null,
    branch text not null,
    head text not null,
    checked boolean not null default false,
    written boolean not null default false,
    primary key (allocation, branch)
);

create table task_ref_merges (
    sha text primary key,
    issue text not null,
    branch text not null,
    joins_need boolean not null,
    first_need_head text not null default ''
);
create index task_ref_merges_issue on task_ref_merges (issue);

alter table cleared_pull_requests add column retired_task boolean not null default false;
