-- 0122_artifact_versions_block_index_trigger.up.sql
-- replaces: 0122_artifact_versions_block_index_trigger.up.sql sha256:906e0b2990a93ae7874bcfc4456dca887342cf3cff869992f04c7774db7cf128
-- Every document version any build writes marks its document's blocks owed (0121's
-- document_block_versions), so a version a build that predates the block index writes during the
-- roll is indexed by the reconciliation, and a block-aware build's own index, in the same
-- transaction after the insert, leaves the row indexed. An image or file version carries no
-- markdown and owes nothing. Its own migration, so the transaction holds artifact_versions' lock
-- alone (0074's precedent).
--
-- The `after insert` trigger on `artifact_versions` calls `document_block_versions_owe` for each
-- version carrying markdown. Adding the trigger takes `SHARE ROW EXCLUSIVE` only on
-- `artifact_versions`; a version write waits behind it while a read does not. It touches no row.
-- replaces: 0122_artifact_versions_block_index_trigger.up.sql sha256:5e58d0b593929625cf85acf71c4decc14230a62c0da11f7c428dd9c189902ff1
create or replace function document_block_versions_owe() returns trigger language plpgsql as $$
begin
  insert into document_block_versions (artifact_id, version) values (new.artifact_id, null)
  on conflict (artifact_id) do update set version = null;
  return null;
end;
$$;
create trigger artifact_versions_block_index_owed after insert on artifact_versions
  for each row when (new.markdown is not null) execute function document_block_versions_owe();
