-- Run the way back before starting an older daemon, which does not clear this mark.
--
-- begin;
-- alter table claims drop column kept_session_resume_generation;
-- delete from schema_version where version = 20261231135517;
-- commit;
alter table claims add column kept_session_resume_generation bigint not null default 0;
