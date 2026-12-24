-- Way back, with every daemon sharing this database stopped: settle outstanding
-- engine waits and back up the database first. The way back discards the stored
-- signals, including session receipts that could satisfy a later wait.
--
-- begin;
-- drop table if exists engine_wait_signals;
-- delete from schema_version where version = 20261223134742;
-- commit;

create table if not exists engine_wait_signals (
    project text not null,
    issue_key text not null,
    event_type text not null,
    match_id text not null,
    session_state text not null,
    run_epoch bigint not null,
    mode_epoch bigint not null,
    event_seq bigint not null,
    primary key (project, issue_key, event_type, match_id, session_state)
);
create index if not exists engine_wait_signals_watermark on engine_wait_signals (project, event_seq desc);
