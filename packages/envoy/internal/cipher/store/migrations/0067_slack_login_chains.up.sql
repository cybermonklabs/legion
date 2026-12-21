-- packages/envoy/internal/cipher/store/migrations/0067_slack_login_chains.up.sql
-- The refresh chain of each Slack sign-in a slack-login secret holds (secrets.SlackLogin): the
-- access token the broker serves, the refresh token its next refresh sends, and the access token's
-- expiry. Slack rotates the refresh token at each refresh and the one it replaced stops working,
-- so the chain cannot stay in the secret store, which only the secret's owner writes: it lives
-- here, where every broker pod reads it, and Store.WithSlackLoginChain replaces it under the row's
-- lock, one refresh at a time.
--
-- chain is a digest of the sign-in's refresh token as its stored value holds it, and names the row:
-- a chain is its sign-in's, so two stored secrets that hold one sign-in share one row, and a new
-- sign-in stored over the old one starts a row of its own. sealed is the chain, sealed by the
-- broker with AES-256-GCM under a key drawn from that refresh token, which this database never
-- holds: no column holds a token in the clear, and the database alone opens nothing. It is null
-- once retired_at is set, when no stored secret held the chain any more, and the row stays so that
-- the sign-in's value, whose refresh token Slack has replaced, seeds no new chain. refreshed_at is
-- when a refresh last replaced the chain, null while it is still the sign-in's own.
create table if not exists slack_login_chains (
  chain text primary key,
  sealed bytea,
  created_at timestamptz not null default now(),
  refreshed_at timestamptz,
  retired_at timestamptz,
  check ((sealed is null) = (retired_at is not null))
);

-- Each stored secret's policy name (source) that has used a chain and has not since moved to
-- another chain for a day, nor gone a day unused while the store no longer holds it: the stored
-- secrets that may still hold the chain's sign-in. used_at is the source's last use of the chain.
-- A chain is retired only once none is left.
create table if not exists slack_login_chain_sources (
  chain text not null,
  source text not null,
  used_at timestamptz not null default now(),
  primary key (chain, source)
);

-- One row for each refresh of a chain that a use has claimed and not ended: the refresh token is
-- on its way to Slack, or about to be. A use writes it under the chain's row lock, in the
-- transaction that read the chain, and sends the refresh only once that commits; it stores Slack's
-- answer only while the row is still its own. Any other use that finds the row sends no refresh of
-- its own. holder names the use that claimed it, and started_at when; a row older than the store's
-- bound on a refresh in flight is one whose use never ended it, and the next refresh takes its
-- place.
create table if not exists slack_login_refreshes (
  chain text primary key,
  holder text not null,
  started_at timestamptz not null default now()
);
