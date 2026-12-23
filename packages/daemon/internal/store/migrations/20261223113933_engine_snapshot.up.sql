create table engine_watermarks (
    project text primary key,
    event_seq bigint not null check (event_seq >= 0)
);

create table engine_rank (
    project text primary key,
    rank_revision bigint not null,
    ordered_keys text[] not null
);

alter table engine_issues
    add column mode_state text not null default '',
    add column eligible boolean not null default false,
    add column eligibility_revision bigint not null default 0,
    add column close_basis_holds boolean not null default false,
    add column basis_revision bigint not null default 0,
    add column created_at timestamptz;

create index engine_issues_project on engine_issues (project);
