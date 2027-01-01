-- The stop of the new NATS servers, in tables of its own with the columns of today's (0001_nats_hold.up.sql).
-- A release that does not know them reads the whole log and every journal of today's stop, so rows of another
-- stop there would spoil its restore.
create table nats_hold_native (
  -- squawk-ignore prefer-bigint-over-smallint
  id smallint primary key check (id = 1),
  gen bigint not null check (gen >= 0),
  phase text not null check (phase in ('released', 'prepare', 'held')),
  hold_id text not null,
  reason text not null,
  updated_at timestamptz not null,
  updated_by text not null,
  signed_at timestamptz not null,
  sig text not null
);

create table nats_hold_native_log (
  gen bigint primary key,
  phase text not null,
  hold_id text not null,
  reason text not null,
  written_at timestamptz not null,
  written_by text not null,
  signed_at timestamptz not null,
  sig text not null
);

create table nats_hold_native_records (
  hold_id text not null,
  kind text not null check (kind in ('cohort', 'convert', 'done', 'selection')),
  key text not null,
  value jsonb not null,
  gen bigint not null check (gen >= 1),
  written_at timestamptz not null,
  sig text not null,
  primary key (hold_id, kind, key)
);

create table nats_hold_native_record_deletes (
  hold_id text not null,
  kind text not null check (kind in ('cohort', 'convert', 'done', 'selection')),
  key text not null,
  gen bigint not null check (gen >= 1),
  deleted_at timestamptz not null,
  sig text not null,
  primary key (hold_id, kind, key)
);

-- When today's servers alone answered that no connection is left, while the same login may still have one on the
-- new servers. The row stays open until the longest login from before its end is over.
alter table nats_cuts add column answered_at timestamptz;
