create table engine_requests (
    request_id uuid primary key,
    kind text not null,
    issue_key text not null,
    run_epoch bigint not null,
    mode_epoch bigint not null,
    expected_revision bigint not null,
    payload bytea not null,
    payload_sha256 bytea not null,
    outbox_id bigint not null default 0,
    state text not null default 'owed' check (state in ('owed', 'committed', 'refused', 'cancelled')),
    answer jsonb,
    owed_since timestamptz not null,
    answered_at timestamptz
);

create index engine_requests_owed_issue on engine_requests (issue_key, run_epoch) where state = 'owed';
