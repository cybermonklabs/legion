-- Way back, with every daemon sharing this database stopped: drop the local launch
-- attempts and their receipts. This does not stop sessions that are still running.
-- Reconcile those sessions and back up the database before running the way back.
-- Run the declared waits way back first; its foreign key names this table.
--
-- begin;
-- drop table if exists session_attempts;
-- delete from schema_version where version = 20261223075633;
-- commit;

create table session_attempts (
    attempt_id uuid primary key,
    issue_key text not null,
    revision bigint not null,
    run_epoch bigint not null,
    mode_epoch bigint not null,
    role text not null,
    agent_key text not null default '',
    request_id uuid,
    replaces_attempt_id uuid unique references session_attempts (attempt_id),
    runtime_handle text not null default '',
    claim_token text not null,
    launch_generation bigint not null default 0,
    session_id text not null default '',
    state text not null check (state in ('wanted', 'starting', 'running', 'waiting', 'failed', 'exhausted', 'ended')),
    cause text not null default '',
    intent_at timestamptz not null,
    receipt_at timestamptz,
    first_turn_sent_at timestamptz,
    ended_at timestamptz
);

create unique index session_attempts_live_claim on session_attempts (claim_token)
    where state in ('wanted', 'starting', 'running', 'waiting');

create unique index session_attempts_request_intent on session_attempts (request_id)
    where replaces_attempt_id is null;

create index session_attempts_first_turn_due on session_attempts (issue_key, receipt_at)
    where state = 'running' and request_id is not null and first_turn_sent_at is null;
