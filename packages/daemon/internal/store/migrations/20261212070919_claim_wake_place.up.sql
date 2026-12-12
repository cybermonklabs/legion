-- 20261212070919_claim_wake_place.up.sql — keep a stopped launch's pacing position.
--
-- The nullable column adds no value to existing rows and does not rewrite claims. The previous
-- release neither reads nor writes it. When that release changes a claim's state or generation,
-- the trigger clears a position it did not update, so a later release cannot reuse a stale one.
-- A current claim write advances the position's revision in the same statement as its state.
--
-- To roll back, with every daemon of this database stopped, run this transaction before the old
-- release starts. It removes the saved positions and makes the migration run again on roll-forward:
--
-- begin;
-- drop trigger if exists claims_clear_legacy_wake_place on claims;
-- drop function if exists clear_legacy_wake_place();
-- alter table claims drop column if exists wake_place;
-- delete from schema_version where version = 20261212070919;
-- commit;

alter table claims add column wake_place jsonb;

create function clear_legacy_wake_place() returns trigger language plpgsql as $$
begin
  if (new.state is distinct from old.state or new.generation is distinct from old.generation)
     and new.wake_place is not distinct from old.wake_place then
    new.wake_place := null;
  end if;
  return new;
end;
$$;

create trigger claims_clear_legacy_wake_place before update of state, generation on claims
for each row when (old.wake_place is not null) execute function clear_legacy_wake_place();
