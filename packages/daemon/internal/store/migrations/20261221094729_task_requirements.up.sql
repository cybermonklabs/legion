-- NULL distinguishes a task written without citations projected from its plan.
-- Stop the daemon before running the way back.
--
-- begin;
-- alter table plan_tasks drop column requirements;
-- delete from schema_version where version = 20261221094729;
-- commit;

alter table plan_tasks add column requirements jsonb
  check (requirements is null or jsonb_typeof(requirements) = 'array');
