-- A failed rerun may wait for other reports before it returns the task. The way back
-- loses the selected return place, not the evidence or the work.
--
-- begin;
-- alter table task_attestations drop column if exists return_to;
-- delete from schema_version where version = 20261222042114;
-- commit;
alter table task_attestations add column return_to integer not null default 0;
