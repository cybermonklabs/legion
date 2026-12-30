create table ordinary_grade_budgets (
    installation_id bigint primary key check (installation_id > 0),
    reset_at timestamptz not null,
    observed_at timestamptz not null check (observed_at < reset_at),
    remaining bigint not null check (remaining between 0 and 15000),
    forwards bigint not null default 0 check (forwards between 0 and 2000),
    closed boolean not null default false,
    last_finished_at timestamptz
);

create table ordinary_grade_budget_leases (
    installation_id bigint not null references ordinary_grade_budgets (installation_id),
    id bigint generated always as identity,
    forward_number bigint not null check (forward_number between 1 and 2000),
    earlier_active bigint not null check (earlier_active between 0 and 3 and earlier_active < forward_number),
    forward_deadline timestamptz not null,
    primary key (installation_id, id)
);
