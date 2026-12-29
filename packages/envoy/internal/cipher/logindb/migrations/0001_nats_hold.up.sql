-- The writer hold's tables of internal/cipher/natshold, in the words of
-- internal/cipher/store/migrations/0044_nats_hold.up.sql, whose comments say what each one holds. Where
-- the login's tables stand in the broker's own database, that migration has made them, with their rows.
create table if not exists nats_hold (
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

create table if not exists nats_hold_log (
  gen bigint primary key,
  phase text not null,
  hold_id text not null,
  reason text not null,
  written_at timestamptz not null,
  written_by text not null,
  signed_at timestamptz not null,
  sig text not null
);

create table if not exists nats_hold_records (
  hold_id text not null,
  kind text not null check (kind in ('cohort', 'convert', 'done', 'selection')),
  key text not null,
  value jsonb not null,
  gen bigint not null check (gen >= 1),
  written_at timestamptz not null,
  sig text not null,
  primary key (hold_id, kind, key)
);

create table if not exists nats_hold_record_deletes (
  hold_id text not null,
  kind text not null check (kind in ('cohort', 'convert', 'done', 'selection')),
  key text not null,
  gen bigint not null check (gen >= 1),
  deleted_at timestamptz not null,
  sig text not null,
  primary key (hold_id, kind, key)
);

create table if not exists nats_cutover (
  family text primary key,
  state text not null check (state in ('done', 'rolled_back')),
  hold_id text not null,
  hold_gen bigint not null,
  written_at timestamptz not null,
  written_by text not null,
  sig text not null
);
