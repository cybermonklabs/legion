-- It carries no way back: earlier daemons leave the release receipts alone.

create table task_outside_grants (
    team_run uuid not null references task_issue_custody(team_run) on delete cascade,
    issue text not null,
    task_key text not null,
    attempt uuid not null,
    release_id uuid,
    primary key (team_run, issue, task_key, attempt)
);
