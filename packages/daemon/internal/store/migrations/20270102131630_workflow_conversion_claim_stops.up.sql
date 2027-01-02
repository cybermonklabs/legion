-- Store.Migrate also runs these definitions before the older migrations that erase the source rows.
-- This migration carries no way back: keep the only surviving copies of the Stop source and refused starts.
create table if not exists workflow_conversion_claim_stops (
  token text not null,
  generation bigint not null,
  project text not null,
  issue text not null,
  source text not null check (source in ('operator', 'controller', 'retired')),
  session text not null,
  locator jsonb,
  retired_at_write_mark bigint,
  primary key (token, generation)
);

create table if not exists workflow_conversion_start_writes (
  outbox_id bigint primary key,
  token text not null,
  generation bigint not null,
  write_mark bigint not null,
  stopped boolean not null,
  payload jsonb not null,
  foreign key (token, generation) references workflow_conversion_claim_stops (token, generation)
);

create index if not exists workflow_conversion_start_writes_resume
  on workflow_conversion_start_writes (token, generation) where not stopped;
