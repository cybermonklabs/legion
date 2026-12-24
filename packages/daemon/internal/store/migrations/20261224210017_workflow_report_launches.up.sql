-- The first prompt chooses whether a binding is usable. Keeping that choice prevents a late
-- Dispatch reply or a daemon restart from changing an already delivered legacy task.
--
-- Before rolling back, let the daemon settle accepted reports in Dispatch. The earlier
-- daemon cannot apply them. Run this transaction with all daemons on the database stopped:
--
-- begin;
-- delete from outbox where kind = 'report_read';
-- delete from outbox where kind = 'agent_message' and payload ? 'report';
-- update outbox set payload = payload - 'reportable'
--   where kind = 'step_record' and payload ? 'reportable';
-- update step_starts set record = record - 'reportable' where record ? 'reportable';
-- drop table if exists workflow_report_return_notices;
-- drop table if exists workflow_report_launches;
-- delete from schema_version where version = 20261224210017;
-- commit;

create table workflow_report_launches (
    issue text not null references issues(key) on delete cascade,
    run uuid not null,
    launch bigint not null check (launch > 0),
    claim text not null,
    role text not null,
    session text not null,
    binding_id uuid not null,
    prepared boolean not null default false,
    given boolean,
    task_context jsonb,
    retired boolean not null default false,
    primary key (run, launch)
);

create index workflow_report_launches_current
    on workflow_report_launches (claim, launch desc)
    where given;

create table workflow_report_return_notices (
    issue text not null references issues(key) on delete cascade,
    receipt uuid primary key
);
