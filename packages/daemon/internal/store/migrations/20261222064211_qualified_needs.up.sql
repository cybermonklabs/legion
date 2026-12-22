-- A qualified need retains the other issue's task block identity even if a later plan reuses
-- the task's slug. Rows predating the feature have no qualified needs to carry forward.
-- The way back discards these references, so finish work with qualified needs before an older
-- daemon serves the database. See docs/rollbacks/20261222064211_qualified_needs.md.
--
-- begin;
-- alter table if exists plan_tasks drop column if exists qualified_needs;
-- delete from schema_version where version = 20261222064211;
-- commit;
alter table plan_tasks add column qualified_needs jsonb not null default '[]'::jsonb;
create index plan_tasks_qualified_needs on plan_tasks using gin (qualified_needs jsonb_path_ops)
  where qualified_needs <> '[]'::jsonb;
