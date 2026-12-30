-- Run the way back before starting an older daemon. An older daemon leaves the mark
-- untouched when it starts or ends a claim, so a later boot could replay a settled launch.
--
-- begin;
-- alter table claims drop column boot_relaunch_owed;
-- delete from schema_version where version = 20261230195906;
-- commit;
alter table claims add column boot_relaunch_owed boolean not null default false;
