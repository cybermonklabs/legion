-- slack_login_chains: each slack-login secret's live Slack refresh chain (secrets.SlackLogin). The
-- pair is Cloud KMS ciphertext (BROKER_SLACK_CHAIN_KMS_KEY); every other column is not secret. A new
-- stored seed is a new row, keyed by the SHA-256 of its refresh token. Only refresh_claim_id
-- authorizes a write from an in-flight claim.
-- last_committed_claim_id distinguishes a lost commit reply from a superseded claim.
create table if not exists slack_login_chains (
  source text not null,
  seed_digest text not null check (seed_digest ~ '^[0-9a-f]{64}$'),
  sealed_pair bytea,
  refresh_digest text not null check (refresh_digest ~ '^[0-9a-f]{64}$'),
  access_expires_at timestamptz,
  team_id text,
  user_id text,
  refresh_count bigint not null default 0 check (refresh_count >= 0),
  refreshed_at timestamptz,
  refused_code text,
  refused_at timestamptz,
  refresh_sent_at timestamptz,
  refresh_sent_from text check (refresh_sent_from ~ '^[0-9a-f]{64}$'),
  refresh_claim_id uuid,
  last_committed_claim_id uuid,
  created_at timestamptz not null default now(),
  primary key (source, seed_digest),
  check ((sealed_pair is null) = (access_expires_at is null)),
  check ((refresh_sent_at is null) = (refresh_sent_from is null)),
  check ((refresh_sent_at is null) = (refresh_claim_id is null))
);

-- Keep retired seed digests after deleting their chains: a request may still hold the old seed.
create table if not exists slack_login_retired_seeds (
  source text not null,
  seed_digest text not null check (seed_digest ~ '^[0-9a-f]{64}$'),
  primary key (source, seed_digest)
);
