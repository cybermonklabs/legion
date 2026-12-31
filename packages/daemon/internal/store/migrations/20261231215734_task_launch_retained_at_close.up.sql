-- A verified root close records which exact generated retro launch it kept. Older daemons can
-- leave this nullable timestamp in place and ignore it.
--
-- To drop the column, stop every daemon sharing the database and run this transaction:
--
-- begin;
-- alter table task_agent_launches drop column if exists retained_at_verified_close;
-- delete from schema_version where version = 20261231215734;
-- commit;
alter table task_agent_launches add column retained_at_verified_close timestamptz;
