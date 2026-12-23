-- A registration's address never changes. A former generation's active registration
-- can still receive a copy confirmed for it before replacement, until closed or expired.
create table oauth_delivery_registrations (
  id uuid primary key default gen_random_uuid(),
  session text not null,
  binding_id uuid not null,
  credential_id text not null,
  owner_listener text not null,
  person text not null,
  project_scope text not null,
  projects text[] not null,
  edge boolean not null,
  publisher uuid,
  expires_at timestamptz not null,
  active boolean not null default false,
  closed_at timestamptz
);

create index oauth_delivery_registrations_current on oauth_delivery_registrations(session, binding_id)
  where active and closed_at is null;
create index oauth_delivery_registrations_expiry on oauth_delivery_registrations(expires_at);

create table oauth_delivery_addresses (
  id uuid primary key,
  session text not null,
  binding_id uuid not null,
  stream_id text not null,
  stream_seq bigint not null check (stream_seq > 0),
  state text not null check (state in ('confirmed', 'withheld')),
  registrations text[] not null,
  confirmed_at timestamptz not null default clock_timestamp(),
  check ((state = 'confirmed') = (cardinality(registrations) > 0))
);

create index oauth_delivery_addresses_confirmed_at on oauth_delivery_addresses(confirmed_at);

-- A promise is created before transport acceptance starts. An unresolved promise has
-- no expiry: losing a listener or its network connection is not a proof of cancellation.
create table oauth_delivery_publishers (
  id uuid primary key,
  owner_listener text not null
);

create table oauth_delivery_privacy_gate (
  project text primary key,
  closed_revision bigint not null default -1
);

create table oauth_delivery_promises (
  id uuid primary key,
  publisher uuid not null references oauth_delivery_publishers(id),
  projects text[] not null,
  settled_at timestamptz
);

create index oauth_delivery_promises_unsettled on oauth_delivery_promises using gin(projects)
  where settled_at is null;
