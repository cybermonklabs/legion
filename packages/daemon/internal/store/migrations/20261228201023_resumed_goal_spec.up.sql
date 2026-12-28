-- Stop every daemon sharing the database before running the way back.
--
-- begin;
-- alter table issues drop column if exists resumed_goal_spec;
-- delete from schema_version where version = 20261228201023;
-- commit;

alter table issues add column resumed_goal_spec text not null default '';
