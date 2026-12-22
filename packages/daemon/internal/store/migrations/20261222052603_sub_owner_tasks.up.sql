-- End runs that still use sub-owner steps before rollback: earlier daemons cannot run them.
--
-- begin;
-- delete from outbox where kind in ('sub_workflow_bind', 'sub_workflow_inclusion')
--     or (kind = 'notice' and payload->>'kind' = 'parts-done');
-- delete from outbox where kind = 'supervise' and payload->>'role' = 'sub-owner';
-- drop table sub_workflow_merges;
-- drop table staged_plan_versions;
-- delete from sub_workflows where view;
-- alter table sub_workflows drop column view, drop column started, drop column revision,
--     drop column reported_generation, drop column reported_version, drop column reported_heads, drop column reported_tasks,
--     drop column reported_nested, drop column report_current, drop column report_revision;
-- alter table plan_tasks drop column owner, drop column part_of;
-- alter table issue_plans drop column parts_only;
-- delete from schema_version where version = 20261222052603;
-- commit;
alter table plan_tasks add column owner text not null default '', add column part_of text not null default '';
alter table issue_plans add column parts_only boolean not null default false;

alter table sub_workflows add column view boolean not null default false,
    add column started boolean not null default false,
    add column revision bigint not null default 0 check (revision >= 0),
    add column reported_generation bigint not null default 0,
    add column reported_version integer not null default 0,
    add column reported_heads jsonb not null default '{}',
    add column reported_tasks jsonb not null default '{}',
    add column reported_nested jsonb not null default '{}',
    add column report_current boolean not null default false,
    add column report_revision bigint not null default 0;

create table sub_workflow_merges (
    child text not null,
    generation bigint not null,
    required_heads jsonb not null,
    repo text not null,
    number integer not null,
    head text not null,
    merge_commit text not null,
    primary key (child, merge_commit)
);

create table staged_plan_versions (
    issue text not null,
    generation bigint not null,
    artifact_id text not null,
    version integer not null,
    expected_version integer not null,
    fact jsonb,
    operation uuid unique not null,
    created_at timestamptz not null,
    state text not null default 'pending' check (state in ('pending', 'taken', 'refused')),
    code text not null default '',
    message text not null default '',
    settled_at timestamptz,
    check ((state = 'pending') = (fact is not null)),
    check ((state = 'pending') = (settled_at is null)),
    primary key (issue, artifact_id, version)
);

create unique index staged_plan_versions_pending_issue on staged_plan_versions (issue) where state = 'pending';
