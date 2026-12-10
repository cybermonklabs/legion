-- 20261126042544_model_requests.up.sql — the model requests each project's hosts report, kept for
-- the provider's headroom of admission by signals, the token limit each minute of them is read
-- against, and the turns of each claim, which say where a host that reports no requests left the
-- record incomplete.
--
-- Adds four tables for the provider headroom signal (signals.ProviderAt, record.Store.ProviderMinutes):
--   - model_requests and model_request_minutes: kept requests and per-minute rollups
--     (record.Store.KeepModelRequests, admit's keepSignalFacts).
--   - signal_token_limits: configured token limits over time (record.Store.KeepTokenLimit).
--   - claim_turns: per-turn intervals recorded by store's keepClaimTurn on store.Store.PutClaim.
--
-- Every time is a host's, the machines' clock's or the daemon's clock's, never a column default.
-- This migration backfills currently running turns into claim_turns (matching store's keepClaimTurn).
--
-- The migration adds four tables and changes none that an earlier release reads, so a daemon of
-- the release before runs over the migrated database, as a rollback leaves it: it keeps nothing
-- here and moves no row.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon that shares the database stopped and before
-- the release before starts, through psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1. Dropping the
-- four tables, deleting the provider's row of signal_inputs and deleting this version row lets the
-- roll-forward apply this migration anew and record a fresh kept_since at its first boot, from
-- which the provider's headroom counts again, rather than read the requests of a release that kept
-- none since as a quiet hour.
--
-- begin;
-- drop table if exists model_requests;
-- drop table if exists model_request_minutes;
-- drop table if exists signal_token_limits;
-- drop table if exists claim_turns;
-- delete from signal_inputs where input = 'provider';
-- delete from schema_version where version = 20261126042544;
-- commit;
create table model_requests (
    project    text        not null check (project <> ''),
    claim      text        not null check (claim <> ''),
    generation bigint      not null check (generation >= 1),
    id         text        not null check (id <> ''),
    session    text        not null check (session <> ''),
    model      text        not null check (model <> ''),
    ended_at   timestamptz not null,
    uncached   bigint      check (uncached >= 0),
    counted    boolean     not null,
    primary key (project, claim, generation, id)
);
create index model_requests_by_time on model_requests (project, ended_at);
create table model_request_minutes (
    project    text        not null check (project <> ''),
    minute     timestamptz not null,
    uncached   bigint      not null check (uncached >= 0),
    untold     bigint      not null check (untold >= 0),
    primary key (project, minute)
);
create table signal_token_limits (
    project     text        not null check (project <> ''),
    since       timestamptz not null,
    token_limit bigint      check (token_limit >= 1),
    primary key (project, since)
);
create table claim_turns (
    project         text        not null check (project <> ''),
    claim           text        not null check (claim <> ''),
    generation      bigint      not null check (generation >= 0),
    plugin_contract integer     not null,
    started_at      timestamptz not null,
    ended_at        timestamptz,
    primary key (claim, started_at)
);
create index claim_turns_open on claim_turns (claim) where ended_at is null;
create index claim_turns_by_time on claim_turns (project, started_at);
insert into claim_turns (project, claim, generation, plugin_contract, started_at)
select project, token, generation, plugin_contract, last_turn_start from claims
where state = 'working' and last_turn_start is not null and (last_turn_end is null or last_turn_start > last_turn_end);
