-- begin;
-- alter table issues drop column if exists check_states_serial;
-- delete from schema_version where version = 20261224064840;
-- commit;
alter table issues add column check_states_serial bigint default 0;
