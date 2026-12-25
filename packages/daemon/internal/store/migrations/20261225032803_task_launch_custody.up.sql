-- A take request and a launch reservation survive a lost answer or daemon restart.
-- Process state remains in claims. The new launch key identifies which process to examine.
--
-- begin;
-- drop table task_agent_launches;
-- drop table task_take_requests;
-- drop table task_issue_custody;
-- delete from schema_version where version = 20261225032803;
-- commit;

create table task_issue_custody (
    issue text primary key references issues(key) on delete cascade,
    team_run uuid not null unique default gen_random_uuid()
);

create table task_take_requests (
    issue text not null,
    team_run uuid not null references task_issue_custody(team_run) on delete cascade,
    task_key text not null,
    refused boolean not null default false,
    request_id uuid not null unique default gen_random_uuid(),
    readiness_revision bigint not null check (readiness_revision > 0),
    outside_basis jsonb,
    attempt uuid,
    primary key (issue, task_key, team_run, readiness_revision)
);

create unique index unconfirmed_task_take on task_take_requests (issue, task_key, team_run) where attempt is null and not refused;

create table task_agent_launches (
    issue text not null,
    team_run uuid not null references task_issue_custody(team_run) on delete cascade,
    task_key text not null,
    attempt uuid not null,
    launch bigint not null check (launch > 0),
    binding_id uuid not null unique default gen_random_uuid(),
    claim_token text not null,
    placement jsonb,
    session text not null default '',
    process_generation bigint not null default 0 check (process_generation >= 0),
    ended_at timestamptz,
    primary key (issue, attempt, launch)
);

create index task_agent_launches_of_claim on task_agent_launches (issue, claim_token) where ended_at is null;
