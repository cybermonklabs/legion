-- The older daemon names every claims column it reads and writes, so it runs with this column in
-- place or gone. Way back, with all daemons sharing the database stopped, discards the recorded
-- GitHub role ends:
--
-- begin;
-- alter table claims drop column if exists github_role_ends;
-- delete from schema_version where version = 20261224172118;
-- commit;
alter table claims add column github_role_ends jsonb;
