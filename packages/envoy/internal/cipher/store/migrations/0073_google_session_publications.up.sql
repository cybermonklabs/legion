-- packages/envoy/internal/cipher/store/migrations/0073_google_session_publications.up.sql
-- A broker publishes the public keys that verify its Google session assertions to a Secret
-- Manager secret by adding a version. addVersion carries no request id, so a lost answer leaves
-- the caller unable to tell a version it made from one it did not
-- (https://docs.cloud.google.com/secret-manager/docs/reference/rest/v1/projects.secrets/addVersion).
-- A second add would then collect a version per attempt, and nothing afterwards could say which
-- version a reviewer approved.
--
-- google_session_publications holds one row per destination, which is what lets a replica decide
-- without guessing. verified is the newest version number this broker read back by number and
-- found holding exactly the keys it meant to publish, 0 before any. Version numbers start at 1 and
-- increment, so the version an add made is above the one its claim was taken against, and a search
-- for it starts at intent_verified + 1. verified can have passed it already
-- (https://docs.cloud.google.com/secret-manager/docs/reference/rest/v1/projects.secrets.versions#SecretVersion).
--
-- intent_digest is the SHA-256 of a document a replica is about to add, written and committed
-- before the add is sent. While it is set, that add may have landed, so no replica sends another:
-- the row is the mutex, because the advisory lock that serializes a transition ends at its COMMIT
-- and cannot be held across a network call.
--
-- intent_claim identifies the one claim, and is what clears it. A digest cannot: two replicas
-- that publish the same keys produce the same digest, so a reply arriving late from a replaced
-- writer would otherwise clear its replacement's outstanding intent and let a second add go out
-- under the same bytes. intent_verified is the verified value the claim was taken against, so a
-- claim is cleared only against the state it was made from. intent_by and intent_at name the
-- replica that holds it and when, for an operator reading a publication that stopped.
--
-- The claim is cleared only by reading a numbered version that holds those exact bytes, or by an
-- answer that proves the add was refused outright. A timeout, a missing version or an unreadable
-- one clears nothing: a request that timed out may still commit, so a later check finds it. An
-- intent that no check resolves is irreducibly ambiguous, because the service gives an add no
-- request id to ask about afterwards: it is reported as a failed check naming the destination and
-- the claim, and it is not cleared on any elapsed time, since no elapsed time makes an add that
-- has not committed yet one that never will.
create table google_session_publications (
  secret text primary key check (secret <> ''),
  verified bigint not null default 0 check (verified >= 0),
  verified_at timestamptz,
  intent_digest bytea check (intent_digest is null or octet_length(intent_digest) = 32),
  intent_claim text not null default '',
  intent_verified bigint,
  intent_by text not null default '',
  intent_at timestamptz,
  updated_at timestamptz not null,
  check ((intent_digest is null) = (intent_at is null)),
  check ((intent_digest is null) = (intent_by = '')),
  check ((intent_digest is null) = (intent_claim = '')),
  check ((intent_digest is null) = (intent_verified is null))
);
