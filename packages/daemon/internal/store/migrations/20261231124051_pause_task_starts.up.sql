create table project_pause_task_starts (
    id bigint primary key default nextval(pg_get_serial_sequence('outbox', 'id')::regclass),
    pause_id bigint not null references project_pauses (id) on delete cascade,
    issue text not null,
    task text not null,
    attempt text not null,
    claim text not null,
    since timestamptz not null,
    unique (pause_id, issue, task)
);
