-- It carries no way back: an earlier image does not read these projection tables.

create table engine_watermarks (
    project text primary key,
    event_seq bigint not null
);

create table engine_issues (
    issue_key text primary key,
    project text not null,
    status text not null default '',
    revision bigint not null,
    run_epoch bigint not null,
    mode text not null check (mode in ('a1', 'a2')),
    mode_epoch bigint not null,
    legion boolean not null default false,
    applied_event_seq bigint not null
);

create table engine_obligations (
    obligation_id uuid primary key,
    issue_key text not null,
    owed_since timestamptz,
    first_open_event_seq bigint,
    deadline timestamptz,
    state text not null check (state in ('open', 'decided', 'cancelled')),
    applied_event_seq bigint not null
);

create index engine_obligations_open_issue on engine_obligations (issue_key) where state = 'open';
