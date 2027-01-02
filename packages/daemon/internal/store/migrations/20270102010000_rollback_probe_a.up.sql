-- 20270102010000_rollback_probe_a.up.sql: a plant for the release pair of #22007 (not for merge). outbox gains probe_a, which the previous
-- release does not know; its way back keeps its schema_version row.
--
-- begin;
-- alter table outbox drop column probe_a;
-- commit;
alter table outbox add column probe_a bigint;
