-- replaces: 20261118212431_legion_events.up.sql sha256:d59fcd71d0f2cef35dc3e6b4d16fa54ba0e56d77f3461f690e087a696ac17edd
-- replaces: 20261118212431_legion_events.up.sql sha256:c2c4977ab4148d9518dd25fb76a3a65b669d20a4df08967ba3ec3b2cb103103e
alter table legion_reads
  add column kind text not null default 'read' check (kind in ('read', 'events')),
  add column reason text,
  add column recorded_at timestamptz not null default now();

create index legion_reads_project_recorded_at on legion_reads (project, recorded_at desc, id desc);

create table legion_event_cursors (
  project text primary key references projects(key) on delete cascade,
  state_url text not null,
  run text,
  last_seq bigint,
  read_reasons text[] not null default '{}',
  read_owed boolean generated always as (cardinality(read_reasons) > 0) stored,
  last_read_started_at timestamptz,
  read_holder bigint,
  read_holds integer not null default 0,
  state_id text,
  schema_version bigint,
  previous_state_id text,
  previous_state_url text,
  foreign_state_ids text[] not null default '{}',
  released_holders bigint[] not null default '{}',
  skipped_state_ids text[] not null default '{}',
  skipped_seqs bigint[] not null default '{}',
  check (cardinality(skipped_state_ids) = cardinality(skipped_seqs))
);

create table legion_event_parts (
  project text not null references legion_event_cursors(project) on delete cascade,
  first_seq bigint not null,
  last_seq bigint not null,
  run text not null,
  state_id text not null,
  at timestamptz not null,
  bytes integer not null,
  events text not null,
  primary key (project, first_seq)
);

alter table server_processes
  add column legion_state_intake integer not null default 0;
