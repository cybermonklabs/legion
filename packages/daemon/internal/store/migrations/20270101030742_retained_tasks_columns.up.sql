-- Make retained_tasks again, so that it reads plan_tasks.legacy_join_evidence.
-- Postgres expands t.* when it creates a view, and 20261228153504_retained_task_history
-- made this view before 20261228153516_legacy_prepared_join_inputs added the column.
-- No view, rule or function depends on retained_tasks, so it drops without cascade.
--
-- The way back makes the view again without the column, as 20261228153504 left it,
-- so that the way back of 20261228153516 can drop the column. Run it with the daemon stopped.
--
-- begin;
-- do $restore$
-- declare
--   columns text;
-- begin
--   select string_agg(format('t.%I', attname), ', ' order by attnum) into columns from pg_attribute
--     where attrelid = 'plan_tasks'::regclass and attnum > 0 and not attisdropped and attname <> 'legacy_join_evidence';
--   drop view retained_tasks;
--   execute format('create view retained_tasks as select %s, (t.progress).* from plan_tasks t', columns);
-- end $restore$;
-- delete from schema_version where version = 20270101030742;
-- commit;

drop view retained_tasks;
create view retained_tasks as select t.*, (progress).* from plan_tasks t;
