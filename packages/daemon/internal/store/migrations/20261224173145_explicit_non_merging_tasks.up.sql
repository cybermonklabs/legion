-- Keep the column on rollback so a shallow roll-forward keeps the plan's explicit choices.
-- A deeper rollback can drop plan_tasks. Forget this migration so roll-forward can restore the column.
--
-- delete from schema_version where version = 20261224173145;

alter table plan_tasks add column if not exists does_not_merge boolean not null default false;
