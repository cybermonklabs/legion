create table github_grant_budget (
    grant_id uuid not null references grants(id) on delete cascade,
    hour timestamptz not null,
    calls integer not null check (calls >= 0),
    primary key (grant_id, hour)
);
create index github_grant_budget_hour on github_grant_budget (hour);
