-- 20261214120500_delivery_shim_record.up.sql — what a restart knows of the shim's record.
--
-- A task keeps one delivery id across every send, and the shim answers every prompt of an id it
-- holds from the record of the first, so the news a turn's confirmation credits is that record's.
-- shim_record is what the delivery's last write knew of that record (supervise's
-- Delivery.ShimRecord): the generation of the process whose shim holds it, the news it carries
-- where that is known, and whether the shim holds it for certain. A daemon built from the row
-- credits exactly that news, or none where it may differ. Null is a row whose last write knew of
-- no record, which a daemon reads as one carrying the row's own news, since a prompt no write saw
-- carried that; every earlier row is null, and none has a prompt of a kept id behind it.
--
-- An older daemon does not read the column. To roll back, stop every daemon on the database and
-- run this way back before starting older ones. A repeated way back is safe.
--
-- begin;
-- alter table pending_task_deliveries drop column if exists shim_record;
-- delete from schema_version where version=20261214120500;
-- commit;
alter table pending_task_deliveries
	add column shim_record jsonb;
