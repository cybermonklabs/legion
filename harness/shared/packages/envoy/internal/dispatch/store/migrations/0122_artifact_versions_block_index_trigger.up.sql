-- replaces: 0122_artifact_versions_block_index_trigger.up.sql sha256:906e0b2990a93ae7874bcfc4456dca887342cf3cff869992f04c7774db7cf128
-- replaces: 0122_artifact_versions_block_index_trigger.up.sql sha256:5e58d0b593929625cf85acf71c4decc14230a62c0da11f7c428dd9c189902ff1
-- replaces: 0122_artifact_versions_block_index_trigger.up.sql sha256:8d93dff03d3d18d3b2aa13ce951eb66f85bc14a0681cd737cf7487c72179ce81
create or replace function document_block_versions_owe() returns trigger language plpgsql as $$
begin
  insert into document_block_versions (artifact_id, version) values (new.artifact_id, null)
  on conflict (artifact_id) do update set version = null;
  return null;
end;
$$;
create trigger artifact_versions_block_index_owed after insert on artifact_versions
  for each row when (new.markdown is not null) execute function document_block_versions_owe();
