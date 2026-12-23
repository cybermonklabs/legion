-- A failed delivery with no proven ownership is not an unowned event.
-- A null class keeps the existing meaning for old writers and all other intake failures.
--
-- The rollback removes the ownership class but keeps the intake failure rows.
--
-- begin;
-- alter table intake_failures drop column if exists failure_class;
-- delete from schema_version where version = 20261223115713;
-- commit;
alter table intake_failures add column failure_class text
  check (failure_class in ('owner_unread'));
