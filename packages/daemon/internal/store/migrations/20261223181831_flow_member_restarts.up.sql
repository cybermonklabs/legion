-- begin;
-- alter table issues drop column if exists flow_restart_owed;
-- delete from schema_version where version = 20261223181831;
-- commit;

alter table issues add column flow_restart_owed boolean not null default false;
