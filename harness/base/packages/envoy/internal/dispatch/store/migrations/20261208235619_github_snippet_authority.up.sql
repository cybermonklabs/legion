-- Expand only. These tables are new. Earlier builds neither read nor write them.
-- Rollback is an image rollback. No existing row changes, and no old column changes.
-- Tokens use githubTokenSeal. Neither the cache nor its claims contain credentials.
create table github_connections (
  issuer text not null,
  subject text not null,
  state text not null check (state in ('connected', 'reconnect_required', 'unlinked')),
  github_user_id bigint,
  github_login text,
  access_token text,
  refresh_token text,
  access_expires_at timestamptz,
  refresh_expires_at timestamptz,
  connection_generation bigint not null default 1 check (connection_generation > 0),
  token_generation bigint not null default 1 check (token_generation > 0),
  -- One refresh claim per connection: the process that set them spends the refresh token, and
  -- every other process waits for its outcome until refresh_claim_until.
  refresh_claimant uuid,
  refresh_claim_until timestamptz,
  updated_at timestamptz not null default now(),
  check ((refresh_claimant is null) = (refresh_claim_until is null)),
  primary key (issuer, subject),
  check (issuer <> '' and subject <> ''),
  check (access_token is null or access_token like 'gh1:%'),
  check (refresh_token is null or refresh_token like 'gh1:%'),
  check (state <> 'connected' or (coalesce(github_user_id > 0, false) and coalesce(github_login <> '', false) and access_token is not null))
);
create index github_connections_user on github_connections (github_user_id);

-- The signed cookie keeps the PKCE verifier. This row supplies durable expiry and replay state.
-- A completion sets consumed_at before it exchanges the code; an unlink deletes the row.
create table github_pending_links (
  nonce text primary key,
  person text not null,
  issuer text not null,
  subject text not null,
  connection_generation bigint not null,
  created_at timestamptz not null default now(),
  consumed_at timestamptz
);
create index github_pending_links_principal on github_pending_links (issuer, subject);
create index github_pending_links_person on github_pending_links (person);

-- Invalidation only advances this counter. A GitHub answer is valid at its starting generation.
create table github_repository_generations (
  repository text primary key,
  repository_id bigint,
  generation bigint not null default 0 check (generation >= 0)
);
create index github_repository_generations_id on github_repository_generations (repository_id);
create table github_repository_visibility (
  repository text primary key,
  repository_id bigint not null,
  visibility text not null check (visibility in ('', 'PUBLIC', 'PRIVATE', 'INTERNAL')),
  generation bigint not null,
  validated_at timestamptz not null
);
create index github_repository_visibility_id on github_repository_visibility (repository_id);
create table github_reader_proofs (
  issuer text not null,
  subject text not null,
  github_user_id bigint not null,
  connection_generation bigint not null,
  token_generation bigint not null,
  repository text not null,
  repository_generation bigint not null,
  granted boolean not null,
  validated_at timestamptz not null,
  primary key (issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation)
);
create index github_reader_proofs_user on github_reader_proofs (github_user_id, repository);

-- Hash keys keep long legal file paths below PostgreSQL's btree key bound.
-- Every lookup also compares the original key. File eviction charges text, key and entry overhead.
create table github_snippet_files (
  cache_key text primary key,
  repository text not null,
  commit_sha text not null,
  path text not null,
  content text not null,
  undrawable boolean not null,
  charge bigint not null check (charge > 0),
  used_at timestamptz not null default clock_timestamp()
);
create index github_snippet_files_use on github_snippet_files (undrawable, used_at);
create index github_snippet_files_repo on github_snippet_files (repository);
create table github_snippet_refs (
  cache_key text primary key,
  repository text not null,
  blob text not null,
  commit_sha text not null,
  path text not null,
  resolved_at timestamptz not null
);
create index github_snippet_refs_age on github_snippet_refs (resolved_at);
create index github_snippet_refs_repo on github_snippet_refs (repository);
create table github_read_claims (
  read_key text primary key,
  repository text not null,
  claimant uuid not null,
  lease_until timestamptz not null
);
create index github_read_claims_repo on github_read_claims (repository);
