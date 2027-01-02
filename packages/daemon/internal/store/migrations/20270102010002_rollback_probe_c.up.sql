-- 20270102010002_rollback_probe_c.up.sql: a plant for the release pair of #22007 (not for merge). outbox gains probe_c, which the previous
-- release does not know; its way back deletes the row of 20270102010001 and its own.
--
-- begin;
-- alter table outbox drop column probe_c;
-- delete from schema_version where version = 20270102010001;
-- delete from schema_version where version = 20270102010002;
-- commit;
alter table outbox add column probe_c bigint;
