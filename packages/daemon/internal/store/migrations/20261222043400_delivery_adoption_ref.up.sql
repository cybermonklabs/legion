-- The checkout ref survives a restart before a delivery is sent. It is stored with the delivery
-- id so an older writer cannot leave it on a replacement delivery that names no ref.
--
-- Finish imported deliveries before rolling back. Stop every daemon before the way back.
--
-- begin;
-- alter table pending_task_deliveries drop column if exists adoption_ref;
-- delete from schema_version where version=20261222043400;
-- commit;
alter table pending_task_deliveries add column adoption_ref jsonb;
