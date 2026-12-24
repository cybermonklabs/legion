-- begin;
-- update plan_tasks set merges = false where merges is null;
-- alter table plan_tasks alter column merges set not null;
-- delete from schema_version where version = 20261224173145;
-- commit;

alter table plan_tasks alter column merges drop not null;
