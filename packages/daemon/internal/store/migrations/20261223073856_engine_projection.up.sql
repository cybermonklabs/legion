-- Way back, with every daemon sharing this database stopped: drop the cached issues,
-- obligations and replay cursor. Dispatch keeps its journal. On roll-forward the daemon
-- replays that journal from the start.
--
-- begin;
-- drop table if exists engine_obligations, engine_issues, engine_watermarks;
-- delete from schema_version where version = 20261223073856;
-- commit;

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
