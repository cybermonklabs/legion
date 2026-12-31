-- packages/envoy/internal/cipher/store/migrations/0076_session_wakes.up.sql
-- The wakes the broker owes its sessions (wake.Wakes): one row for each request that the sweep
-- expired or denied, written in the transaction that ended the request, before the wake's first
-- send, and deleted once the wake is stored.
-- nonce, event_id and dedupe_key are random and drawn for the row alone, so no session can know
-- one before the wake is stored; every send of the wake carries the row's.
-- lane is the path of the first send, true for the broker's lane and false for the listener's send
-- route. Every repeat takes it, whatever the broker's setting names by then.
-- A broker older than this table neither writes nor reads it: it sends its own wakes at once.
create table session_wakes (
    nonce text primary key check (nonce ~ '^[0-9a-f]{32}$'),
    event_id text not null unique,
    dedupe_key text not null unique,
    session_id text not null check (session_id <> ''),
    request_id uuid not null,
    state text not null,
    lane boolean not null,
    recorded_at timestamptz not null,
    send_after timestamptz not null
);
