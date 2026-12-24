-- Way back, with every daemon sharing this database stopped: keep the fact
-- receipts. The E1 migration for declared waits already owns this column.
--
-- begin;
-- delete from schema_version where version = 20261223084550;
-- commit;

alter table declared_waits add column if not exists fact_recorded_at timestamptz;
