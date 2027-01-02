-- A claim whose retry budget ran out stays in state 'failed' and records when in exhausted_at.
-- A daemon that does not read the column sees the failed claim it saw before, so a rollback needs
-- no way back; one that drops the column loses only which failed claims ran out their budget.
-- With every daemon sharing the database stopped, the way back is this transaction:
--
-- begin;
-- alter table claims drop column if exists exhausted_at;
-- delete from schema_version where version = 20261231045000;
-- commit;
alter table claims add column exhausted_at timestamptz;
