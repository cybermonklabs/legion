-- An image rollback to a release that does not use this column needs no schema change.
-- Stop migration runners that include this migration before rolling it back, or they can drop the column again.
-- Before running a release that needs it, run these statements in one transaction:
--   alter table merge_bot_stagings add column first_failure jsonb;
--   delete from schema_migrations where version = 20261224115352;
-- Restoring the column does not restore its old values.
-- squawk-ignore ban-drop-column
alter table merge_bot_stagings drop column first_failure;
