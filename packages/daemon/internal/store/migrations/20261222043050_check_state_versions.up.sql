-- The previous version is unknown until Dispatch publishes a check state for it.
-- The way back leaves the check states but loses their effective versions.
--
-- begin;
-- alter table check_states drop column if exists check_version;
-- delete from schema_version where version = 20261222043050;
-- commit;
alter table check_states add column check_version integer not null default 0;
