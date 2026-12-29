-- It carries no way back: earlier daemons leave these tables alone. A later upgrade
-- needs the existing custody to match imported work and retry pending takes.

create table task_issue_custody (
    issue text primary key,
    team_run uuid not null unique default gen_random_uuid()
);

create trigger task_issue_custody_tree_fence after insert or update or delete on task_issue_custody
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger task_issue_custody_truncate_fence before truncate on task_issue_custody
  for each statement execute function legion_tree_fence();

create table task_take_requests (
    issue text not null references task_issue_custody(issue) on delete cascade,
    task_key text not null,
    refused boolean not null default false,
    request_id uuid not null unique default gen_random_uuid(),
    readiness_revision bigint not null check (readiness_revision > 0),
    attempt uuid,
    primary key (issue, task_key, readiness_revision)
);

create unique index unconfirmed_task_take on task_take_requests (issue, task_key) where attempt is null and not refused;

create trigger task_take_requests_tree_fence after insert or update or delete on task_take_requests
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger task_take_requests_truncate_fence before truncate on task_take_requests
  for each statement execute function legion_tree_fence();

create table task_agent_launches (
    issue text not null references task_issue_custody(issue) on delete cascade,
    task_key text not null,
    attempt uuid not null,
    launch bigint not null check (launch > 0),
    binding_id uuid not null unique default gen_random_uuid(),
    claim_token text not null,
    session text not null default '',
    process_generation bigint not null default 0 check (process_generation >= 0),
    process_locator jsonb,
    ended_at timestamptz,
    primary key (issue, attempt, launch)
);

create index task_agent_launches_of_claim on task_agent_launches (claim_token);
create index task_agent_launches_of_task on task_agent_launches (issue, task_key);

create trigger task_agent_launches_tree_fence after insert or update or delete on task_agent_launches
  for each row execute function legion_tree_fence('issue', 'issue');
create trigger task_agent_launches_truncate_fence before truncate on task_agent_launches
  for each statement execute function legion_tree_fence();
