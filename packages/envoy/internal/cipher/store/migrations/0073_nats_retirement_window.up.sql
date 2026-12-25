-- packages/envoy/internal/cipher/store/migrations/0073_nats_retirement_window.up.sql
-- The retirement window: the one row (id 1) beside the writer hold's that says whether the operator
-- may write the key legacy-relay of the bucket envoy_retirements, and to whose connection the auth
-- service gives that right (internal/cipher/natscallout). It lives here for nats_hold's reason: no
-- NATS user can write it, and each row carries the operator's Ed25519 signature
-- (signedrecord.RetirementWindow). The migration inserts no row: the first is the operator's open.
--
-- gen goes up by one with each open and each close, which signs the gen it stores. state is open,
-- closed, or disconnected: closed, with the closer's word that the window's writer closed its
-- connection first. hold_gen is the gen of the released hold row the window opened under, so a new
-- open waits for a hold's row above it. opened_at, lapses_at and closed_at are this database's
-- clock, which alone judges the lapse, so no signature covers them.
create table nats_retirement_window (
  id smallint primary key check (id = 1),
  gen bigint not null check (gen >= 1),
  state text not null check (state in ('open', 'closed', 'disconnected')),
  hold_gen bigint not null check (hold_gen >= 0),
  opened_at timestamptz not null,
  lapses_at timestamptz not null check (lapses_at > opened_at),
  closed_at timestamptz,
  written_by text not null,
  signed_at timestamptz not null,
  sig text not null,
  check ((state = 'open') = (closed_at is null))
);
