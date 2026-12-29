create table google_account_live_tokens (
  account text primary key,
  grant_id uuid not null,
  reservation_id uuid,
  released boolean not null default true,
  expires_at timestamptz not null
);
create index google_account_live_tokens_expiry on google_account_live_tokens (expires_at);

-- A grant ends once its secret's one-live-token tag has changed since it was decided, also when a
-- later change restores the policy it was decided under, which no comparison of the two policies
-- shows. One row for each stored secret that has carried the tag, by the name the policy serves it
-- under: the tag's value at the last committed policy revision that listed the secret (null once
-- the tag is gone) and the revision that last changed it, written in that revision's transaction.
-- A secret a revision does not list keeps its row, so a deleted secret restored with the same tag
-- has not changed.
create table one_live_token_tags (
  secret text primary key,
  tag text,
  revision bigint not null references policy_revisions(revision)
);
