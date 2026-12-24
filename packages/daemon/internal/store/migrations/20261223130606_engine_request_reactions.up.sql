-- Way back, with every daemon sharing this database stopped: discard the local
-- wait signals and cancellation deadlines. Settle outstanding waits and
-- cancellations, then back up the database before running the way back.
--
-- begin;
-- drop table if exists engine_wait_signals;
-- drop index if exists session_attempts_cancel_due;
-- drop index if exists session_attempts_keyed;
-- alter table if exists session_attempts drop column if exists cancel_due_at;
-- delete from schema_version where version = 20261223130606;
-- commit;

alter table session_attempts add column cancel_due_at timestamptz;

create index session_attempts_keyed on session_attempts (issue_key, agent_key, intent_at, attempt_id)
    where agent_key <> '' and request_id is not null;
create index session_attempts_cancel_due on session_attempts (cancel_due_at)
    where state in ('wanted', 'starting', 'running', 'waiting') and cancel_due_at is not null;

create table if not exists engine_wait_signals (
    project text not null,
    issue_key text not null,
    event_type text not null,
    match_id text not null,
    run_epoch bigint not null,
    mode_epoch bigint not null,
    event_seq bigint not null,
    primary key (project, issue_key, event_type, match_id)
);
create index if not exists engine_wait_signals_watermark on engine_wait_signals (project, event_seq desc);
