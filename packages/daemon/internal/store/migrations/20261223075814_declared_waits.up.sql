-- Way back, with every daemon sharing this database stopped: drop the engine waits
-- and their local delivery receipts. Settle outstanding waits and back up the
-- database before running the way back. The release before E1 reads only legacy waits.
--
-- begin;
-- drop table if exists declared_waits;
-- delete from schema_version where version = 20261223075814;
-- commit;

create table declared_waits (
    attempt_id uuid not null references session_attempts (attempt_id),
    wait_id text not null,
    issue_key text not null,
    run_epoch bigint not null,
    mode_epoch bigint not null,
    session_id text not null,
    waiting_on text not null,
    ends_on jsonb not null,
    deadline timestamptz not null,
    state text not null check (state in ('open', 'woken', 'superseded')),
    declared_at timestamptz not null,
    declared_event_seq bigint not null,
    fact_recorded_at timestamptz,
    wake_started boolean not null default false,
    delivered_at timestamptz,
    wake_fact_recorded_at timestamptz,
    primary key (attempt_id, wait_id)
);

create unique index declared_waits_one_open on declared_waits (attempt_id) where state = 'open';
create index declared_waits_open_deadline on declared_waits (deadline) where state = 'open';
create index declared_waits_open_issue on declared_waits (issue_key) where state = 'open';
