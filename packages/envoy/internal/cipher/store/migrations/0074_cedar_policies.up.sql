create table policy_changes (
  id uuid primary key,
  author text not null,
  via text not null check (via in ('page','command','api','file','conversion')),
  items jsonb not null,
  base_revision bigint references policy_revisions(revision),
  report jsonb,
  report_hash text,
  state text not null check (state in ('pending','applied','withdrawn','expired')),
  applied_revision bigint references policy_revisions(revision),
  created_at timestamptz not null default now(),
  expires_at timestamptz not null,
  decided_at timestamptz,
  check ((state = 'applied') = (applied_revision is not null)),
  check (base_revision is not null or via = 'conversion')
);

create table policy_change_approvals (
  change_id uuid not null references policy_changes(id),
  owner text not null,
  approver text not null,
  report_hash text not null,
  at timestamptz not null default now(),
  primary key (change_id, owner)
);

create table cedar_credentials (
  name text not null,
  added_revision bigint not null references policy_revisions(revision),
  removed_revision bigint references policy_revisions(revision),
  store_id text not null,
  attributes jsonb not null,
  change_id uuid not null references policy_changes(id),
  primary key (name, added_revision),
  check (removed_revision is null or removed_revision > added_revision)
);
create unique index cedar_credentials_live on cedar_credentials (name) where removed_revision is null;

create table cedar_profiles (
  name text not null,
  added_revision bigint not null references policy_revisions(revision),
  removed_revision bigint references policy_revisions(revision),
  credential text not null,
  github jsonb not null,
  allow jsonb,
  proxy_kind text not null default '',
  -- One whole proxy kind of this profile's own, as policyrev.EncodePrivateKind writes it; null is
  -- no kind of its own, and never the JSON value null, so a row reads back as it was written.
  private_kind jsonb,
  tier text not null default '' check (tier in ('', 'agent', 'human')),
  binding_app_id text not null default '',
  converted_digest text not null default '',
  converted_content text not null default '',
  change_id uuid not null references policy_changes(id),
  primary key (name, added_revision),
  check (removed_revision is null or removed_revision > added_revision),
  check ((converted_digest = '') = (converted_content = '')),
  check (private_kind is null or (jsonb_typeof(private_kind) = 'object' and proxy_kind <> ''))
);
create unique index cedar_profiles_live on cedar_profiles (name) where removed_revision is null;

create table cedar_policies (
  id text not null,
  added_revision bigint not null references policy_revisions(revision),
  removed_revision bigint references policy_revisions(revision),
  effect text not null check (effect in ('permit','forbid')),
  credentials text[] not null,
  text text not null,
  change_id uuid not null references policy_changes(id),
  primary key (id, added_revision),
  check (removed_revision is null or removed_revision > added_revision)
);
create unique index cedar_policies_live on cedar_policies (id) where removed_revision is null;

create table policy_conversions (
  name text primary key,
  revision bigint not null references policy_revisions(revision),
  change_id uuid not null references policy_changes(id)
);

create table github_request_decisions (
  id uuid primary key,
  at timestamptz not null default now(),
  revision bigint not null references policy_revisions(revision),
  route text not null check (route in ('proxy','app-operation')),
  principal text not null,
  profile text not null,
  kind text not null check (kind in ('automatic','judge','person')),
  lifetime_seconds integer not null,
  session boolean not null,
  project text,
  issue text,
  repositories text[] not null,
  request_type text[] not null,
  host text not null,
  api_host boolean not null,
  method text not null,
  path text not null,
  graphql jsonb,
  allowed boolean not null,
  reason text,
  policies text[] not null,
  check (allowed = (reason is null))
);
create index github_request_decisions_at on github_request_decisions (at);

create table github_request_decision_drops (
  minute timestamptz not null,
  replica text not null,
  dropped bigint not null check (dropped > 0),
  primary key (minute, replica)
);

alter table request_secrets add column deciding_policies text[];

-- The head that the check of a conversion read, as its activation request named it. Zero and empty
-- are an activation that converted nothing.
alter table policy_activations
  add column checked_revision bigint not null default 0 check (checked_revision >= 0),
  add column checked_snapshot_digest text not null default ''
    check ((checked_revision = 0) = (checked_snapshot_digest = ''));
