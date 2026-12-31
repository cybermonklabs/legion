-- 20261231080002_rollback_check_control.up.sql — evidence for the pull-request daemon rollback check (INFRA-10310). Do not merge.
--
-- begin;
-- alter table claims drop column rollback_check_control;
-- delete from schema_version where version = 20261231080002;
-- commit;
alter table claims add column rollback_check_control boolean not null default false;
