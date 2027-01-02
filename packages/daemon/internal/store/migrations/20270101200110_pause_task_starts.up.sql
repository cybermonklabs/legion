-- The pause view's entries are rebuilt from Dispatch during task reconciliation.
--
-- A row is state of its issue's tree, as a row of project_pause_stops is, so the table carries
-- the write fence of the issue class (20261222035058_tree_fence): a write under a tree scope that
-- does not hold the issue's tree raises LGT01, and TRUNCATE needs the exclusive barrier. The way
-- back drops the two triggers with the table.
--
-- begin;
-- drop table project_pause_task_starts;
-- delete from schema_version where version = 20270101200110;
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
create trigger project_pause_task_starts_tree_fence after insert or update or delete on project_pause_task_starts
    for each row execute function legion_tree_fence('issue', 'issue');
create trigger project_pause_task_starts_truncate_fence before truncate on project_pause_task_starts
    for each statement execute function legion_tree_fence();
