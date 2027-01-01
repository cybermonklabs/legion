-- The pause view's entries are rebuilt from Dispatch during task reconciliation.
--
-- begin;
-- drop table project_pause_task_starts;
-- delete from schema_version where version = 20270101070349;
-- commit;
create table project_pause_task_starts (
    id bigint primary key default nextval(pg_get_serial_sequence('outbox', 'id')::regclass),
    pause_id bigint not null,
    issue text not null,
    task text not null,
    attempt text not null,
    claim text not null,
    since timestamptz not null,
    unique (pause_id, issue, task)
);
