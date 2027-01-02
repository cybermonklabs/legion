-- The daemon rollback check's fixture (.github/scripts/ci-daemon-rollback.py): the one migration
-- of the template replay, which only daemon-rollback.yaml commits. It changes nothing a test reads.
--
-- begin;
-- comment on table schema_version is null;
-- delete from schema_version where version = 20270102020300;
-- commit;
comment on table schema_version is 'the daemon rollback check''s fixture';
