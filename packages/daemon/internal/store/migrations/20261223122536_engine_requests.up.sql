-- Before rolling back, stop the daemons and reconcile owed requests against
-- Dispatch. Back up the local ledger; the earlier daemon cannot send these rows.
--
-- begin;
-- delete from outbox where kind = 'engine_request';
-- drop table if exists engine_requests;
-- delete from schema_version where version = 20261223122536;
-- commit;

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
