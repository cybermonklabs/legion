-- 20270102010001_rollback_probe_b.up.sql: a plant for the release pair of #22007 (not for merge). outbox gains probe_b, which the previous
-- release does not know; its way back deletes its own row.
--
-- begin;
-- alter table outbox drop column probe_b;
-- delete from schema_version where version = 20270102010001;
-- commit;
alter table outbox add column probe_b bigint;
