create table workflow_task_waits (
    issue_key text not null,
    id uuid not null,
    attempt uuid not null,
    launch bigint not null,
    session text not null check (session <> ''),
    waiting_on text not null check (waiting_on <> ''),
    wake_at timestamptz not null,
    declared_at timestamptz not null,
    ended_at timestamptz,
    primary key (issue_key, id),
    foreign key (issue_key, attempt, launch) references workflow_run_launches(issue_key, run_id, launch) on delete cascade
);

create unique index workflow_task_one_wait on workflow_task_waits (issue_key, attempt, launch) where ended_at is null;
