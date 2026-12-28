create table google_account_live_tokens (
  account text primary key,
  grant_id uuid not null,
  reservation_id uuid,
  released boolean not null default true,
  expires_at timestamptz not null
);
create index google_account_live_tokens_expiry on google_account_live_tokens (expires_at);
