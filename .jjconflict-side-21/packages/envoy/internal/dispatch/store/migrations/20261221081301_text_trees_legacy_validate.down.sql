-- Rollback of 20261221081301_text_trees_legacy_validate (dispatch://INFRA-9244): it restores the
-- schema that stood before the validation, M1's CHECK text_trees_legacy_versions on the plain
-- text_trees NOT VALID again. Postgres cannot take back a validation, so it drops the CHECK and adds
-- it again NOT VALID, with its name and the expression pg_get_constraintdef reads, in the one
-- transaction of this DO block: a change of the catalog that reads no row. From then on the CHECK
-- holds for every new row, as M1 left it.
--
-- It is the second of the three partitioning migrations' down files; a rollback runs
-- 20261221081302_text_trees_partitioned.down.sql before it and
-- 20261221081300_text_trees_legacy_check.down.sql after it. That header gives the by-hand command
-- and says why no down file deletes a row of schema_migrations.
--
-- Where text_trees holds no validated CHECK of that name - partitioned, its CHECK on the legacy
-- partition, NOT VALID already, or gone - it changes nothing. Run by hand it then takes no lock on
-- text_trees; run as a revert's forward migration pgmigrate's first lock takes SHARE UPDATE
-- EXCLUSIVE on it, which no read or store waits on. Otherwise the drop and the add take ACCESS
-- EXCLUSIVE on text_trees until the transaction ends.
do $$
declare checked text;
begin
  select pg_get_constraintdef(oid) into checked from pg_constraint
   where conrelid = 'public.text_trees'::regclass and conname = 'text_trees_legacy_versions' and convalidated;
  if checked is not null then
    alter table public.text_trees drop constraint text_trees_legacy_versions;
    execute format('alter table public.text_trees add constraint text_trees_legacy_versions %s not valid', checked);
  end if;
end $$;
