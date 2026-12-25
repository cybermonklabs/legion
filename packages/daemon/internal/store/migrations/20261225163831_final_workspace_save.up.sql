-- A final workspace save receipt belongs to the generation that reported it. The trigger clears
-- the receipt when a claim changes generation, including writes by a daemon predating this column.
--
-- The way back runs with the daemon stopped. It removes only the saved receipts and their reset
-- trigger. The earlier daemon neither reads nor writes the receipts.
--
-- begin;
-- drop trigger if exists claims_clear_final_workspace_save on claims;
-- drop function if exists claims_clear_final_workspace_save();
-- alter table claims drop column if exists final_workspace_save;
-- delete from schema_version where version = 20261225163831;
-- commit;
alter table claims add column final_workspace_save jsonb;

create function claims_clear_final_workspace_save() returns trigger language plpgsql as $$
begin
  new.final_workspace_save := null;
  return new;
end;
$$;

create trigger claims_clear_final_workspace_save before update of generation on claims
  for each row
  when (old.generation is distinct from new.generation and old.final_workspace_save is not null)
  execute function claims_clear_final_workspace_save();
