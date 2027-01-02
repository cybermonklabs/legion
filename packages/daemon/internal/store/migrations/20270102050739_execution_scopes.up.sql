-- begin;
-- drop table execution_scopes;
-- delete from schema_version where version = 20270102050739;
-- commit;
create table execution_scopes (
    claim_token text not null,
    generation bigint not null check (generation > 0),
    project text not null,
    issue text not null,
    tree text not null,
    start_binding text not null,
    locator jsonb,
    issued_at timestamptz,
    stop_requested_at timestamptz,
    ended_at timestamptz,
    end_kind text,
    primary key (claim_token, generation),
    check ((ended_at is null) = (end_kind is null)),
    check (end_kind in ('scope-ended', 'pod-lost', 'local-ended', 'start-refused', 'sealed-no-start'))
);

create index execution_scopes_project_issue on execution_scopes (project, issue);
