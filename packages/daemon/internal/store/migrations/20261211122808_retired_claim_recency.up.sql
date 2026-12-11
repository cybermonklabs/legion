-- 20261211122808_retired_claim_recency.up.sql — index recent writes of retired claims.
--
-- Role-holder publication reads recently changed claims even when the issue is absent from the
-- record. claim_retired_writes holds a retired claim's updated_at, indexed by time; active claims
-- have no row. The triggers keep it for this release and an earlier daemon writing the same store;
-- active-to-active writes invoke neither trigger. A sign-off mark that leaves updated_at alone
-- leaves the row alone.
--
-- Backfill eight days, the seven-day publication window plus one day for clock skew between the
-- database and the daemon. The read uses its own cutoff, so the extra day changes no answer. Older
-- retired claims have no row until their next write, which the trigger records. The triggers are
-- installed before the backfill: their table lock makes concurrent claim writes wait until both are
-- ready. The backfill writes the side table, never claims, so it does not rewrite the claims heap.
--
-- The way back stops daemons using the database, drops the triggers, function, index and table,
-- and deletes the version row. The next upgrade backfills from updated_at again.
--
-- begin;
-- drop trigger claims_retired_writes_insert on claims;
-- drop trigger claims_retired_writes_update on claims;
-- drop function claims_sync_retired_writes();
-- drop index claim_retired_writes_written_at;
-- drop table claim_retired_writes;
-- delete from schema_version where version = 20261211122808;
-- commit;

create table claim_retired_writes (
  token text primary key references claims(token) on delete cascade,
  written_at timestamptz not null
);

create function claims_sync_retired_writes() returns trigger language plpgsql as $$
begin
  if new.state = 'retired' then
    insert into claim_retired_writes (token, written_at) values (new.token, new.updated_at)
      on conflict (token) do update set written_at = excluded.written_at
      where claim_retired_writes.written_at is distinct from excluded.written_at;
  elsif tg_op = 'UPDATE' then
    if old.state = 'retired' then
      delete from claim_retired_writes where token = new.token;
    end if;
  end if;
  return new;
end;
$$;

create trigger claims_retired_writes_insert
  after insert on claims for each row
  when (new.state = 'retired') execute function claims_sync_retired_writes();

create trigger claims_retired_writes_update
  after update of updated_at, state on claims for each row
  when (new.state = 'retired' or old.state = 'retired') execute function claims_sync_retired_writes();

insert into claim_retired_writes (token, written_at)
  select token, updated_at from claims where retired and updated_at >= now() - interval '8 days';

create index claim_retired_writes_written_at on claim_retired_writes (written_at) include (token);
analyze claim_retired_writes;
