-- A pending send remembers how to find the GitHub object, never its answer.
create table github_write_intents (
  fingerprint bytea primary key check (octet_length(fingerprint) = 32),
  marker uuid not null,
  send_until timestamptz not null,
  expires_at timestamptz not null check (expires_at > send_until),
  uncertain boolean not null default false
);

create index github_write_intents_expiry on github_write_intents(expires_at);
