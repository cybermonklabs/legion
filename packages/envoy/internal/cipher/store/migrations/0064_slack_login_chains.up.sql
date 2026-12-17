-- packages/envoy/internal/cipher/store/migrations/0064_slack_login_chains.up.sql
-- The refresh chain of each slack-login secret's Slack sign-in (secrets.SlackLogin): the access
-- token the broker serves, the refresh token its next refresh sends, and the access token's
-- expiry. Slack rotates the refresh token at each refresh and the one it replaced stops working,
-- so the chain cannot stay in the secret store, which only the secret's owner writes: it lives
-- here, where every broker pod reads it, and Store.WithSlackLoginChain replaces it under the row's
-- lock, one refresh at a time.
--
-- source is the stored secret's policy name, and chain a digest of the sign-in's refresh token
-- as its stored value holds it, so a new sign-in stored over the old one starts a row of its own.
-- sealed is the chain, sealed by the broker with AES-256-GCM under a key drawn from that refresh
-- token, which this database never holds: no column holds a token in the clear, and the database
-- alone opens nothing. refreshed_at is when a refresh last replaced the chain, null while it is
-- still the sign-in's own.
create table if not exists slack_login_chains (
  source text not null,
  chain text not null,
  sealed bytea not null,
  created_at timestamptz not null default now(),
  refreshed_at timestamptz,
  primary key (source, chain)
);
