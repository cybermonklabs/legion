-- A NATS user must not be able to open its own retirement window, so the row lives in the broker's
-- database beside the hold row and carries the operator's signature.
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
