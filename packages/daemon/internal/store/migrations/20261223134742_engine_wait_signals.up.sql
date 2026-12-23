-- This migration carries no way back: an earlier daemon ignores the table
-- and index. Keep projected wait events so an upgrade can read them again.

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
