-- An older daemon does not read the obligation and can serve with the column in place.
-- Way back, with all daemons sharing the database stopped:
-- begin;
-- alter table issues drop column if exists flow_restart_owed;
-- delete from schema_version where version = 20261223181831;
-- commit;

alter table issues add column flow_restart_owed boolean not null default false;
