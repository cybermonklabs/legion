-- packages/envoy/internal/cipher/store/migrations/0070_oauth_issuer_keys.up.sql
-- The issuer key ring: every key that signs or verifies the broker's opaque tokens and codes
-- (oauth_issuer_keys), the one committed signer (oauth_issuer_generation, whose row lock is the
-- fence every credential write and every activation takes), and, on each credential table, the
-- key that signed the row (signer_key_id). oauthstore/issuer_keys.go reads and writes them.
--
-- Issuer rotation is additive: old writers still omit signer_key_id and sign with the
-- singleton. Do not activate another key until every serving process understands this ring.
-- The initial key keeps the singleton's bytes, including any valid legacy secret longer
-- than 32 bytes. New keys are exactly 32 bytes. Retired rows retain identity, not key material.
create table oauth_issuer_keys (
  id text primary key,
  secret bytea,
  state text not null check (state in ('staged', 'active', 'verifying', 'retired')),
  created_at timestamptz not null default clock_timestamp(),
  eligible_at timestamptz not null,
  activated_at timestamptz,
  retired_at timestamptz,
  verify_until timestamptz not null default 'infinity',
  check ((state = 'retired' and secret is null) or
    (state <> 'retired' and secret is not null and
      (octet_length(secret) = 32 or (id = 'initial' and octet_length(secret) >= 32))) or
    (id = 'initial' and state = 'staged' and secret is null and activated_at is null))
);
create unique index oauth_issuer_one_active on oauth_issuer_keys (state) where state = 'active';
create table oauth_issuer_generation (
  id boolean primary key default true check (id),
  generation bigint not null check (generation > 0),
  signer_key_id text not null references oauth_issuer_keys(id)
);

-- Migrations run before the first Secret call on a fresh database. The old singleton
-- insert remains the only bootstrap authority, even when an old broker wins that insert:
-- this trigger copies whichever secret that insert stored into the ring as the key 'initial'
-- and commits generation 1, and does nothing where the ring already has that key.
create function oauth_bootstrap_issuer_key() returns trigger language plpgsql as $$
begin
  insert into oauth_issuer_keys (id, secret, state, eligible_at, activated_at)
    values ('initial', new.secret, 'active', clock_timestamp(), clock_timestamp())
    on conflict (id) do update set secret = excluded.secret, state = 'active',
      activated_at = excluded.activated_at
    where oauth_issuer_keys.secret is null and oauth_issuer_keys.state = 'staged';
  insert into oauth_issuer_generation (generation, signer_key_id)
    values (1, 'initial') on conflict do nothing;
  return new;
end;
$$;
create trigger oauth_bootstrap_issuer_key after insert on oauth_provider_secret
  for each row execute function oauth_bootstrap_issuer_key();
insert into oauth_issuer_keys (id, secret, state, eligible_at, activated_at)
  select 'initial', secret, 'active', clock_timestamp(), clock_timestamp() from oauth_provider_secret;
-- An empty initial identity lets old writers and fixture imports omit signer_key_id
-- before the first boot. It contains no key and cannot become the signer until Secret.
insert into oauth_issuer_keys (id, secret, state, eligible_at)
  values ('initial', null, 'staged', clock_timestamp()) on conflict do nothing;
insert into oauth_issuer_generation (generation, signer_key_id)
  select 1, id from oauth_issuer_keys where id = 'initial' and secret is not null;

-- The runner applies this migration in a transaction, and each ADD COLUMN holds its table
-- ACCESS EXCLUSIVE until that transaction commits, so a NOT VALID constraint validated later in
-- it would scan the table under the same lock. Each column's default, 'initial', names the
-- oauth_issuer_keys row inserted above, so every existing row satisfies its foreign key.
-- squawk-ignore adding-foreign-key-constraint
alter table oauth_device_codes add column signer_key_id text not null default 'initial' references oauth_issuer_keys(id);
-- squawk-ignore adding-foreign-key-constraint
alter table oauth_access_tokens add column signer_key_id text not null default 'initial' references oauth_issuer_keys(id);
-- squawk-ignore adding-foreign-key-constraint
alter table oauth_narrowed_access_tokens add column signer_key_id text not null default 'initial' references oauth_issuer_keys(id);
-- squawk-ignore adding-foreign-key-constraint
alter table oauth_refresh_tokens add column signer_key_id text not null default 'initial' references oauth_issuer_keys(id);
-- The same transaction refuses CONCURRENTLY. The statements above already hold each of these
-- tables ACCESS EXCLUSIVE until the transaction commits, so a plain build blocks no access that
-- lock does not.
-- squawk-ignore require-concurrent-index-creation
create index oauth_device_codes_signer on oauth_device_codes (signer_key_id, expires_at);
-- squawk-ignore require-concurrent-index-creation
create index oauth_access_tokens_signer on oauth_access_tokens (signer_key_id, expires_at) where active;
-- squawk-ignore require-concurrent-index-creation
create index oauth_narrowed_access_tokens_signer on oauth_narrowed_access_tokens (signer_key_id, expires_at) where active;
-- squawk-ignore require-concurrent-index-creation
create index oauth_refresh_tokens_signer on oauth_refresh_tokens (signer_key_id, expires_at) where active;
