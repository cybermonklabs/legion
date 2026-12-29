-- Older daemons ignore this display projection, which can be retained on rollback.
create table task_close_waits (
    project text not null,
    issue text not null,
    revision bigint not null,
    in_flight jsonb not null,
    primary key (project, issue)
);
