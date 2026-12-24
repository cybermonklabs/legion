-- The legacy A1 leave marks tasks left. Keep their state before this one kind of stop so the
-- next Dispatch epoch can copy their cursors without reviving any old claim or wait.
-- Stop the daemons and resume or back up parked task cursors before this
-- rollback. The previous release cannot carry those cursors into a new run.
--
-- begin;
-- alter table plan_tasks drop column if exists backlog_cursor;
-- delete from schema_version where version = 20261223150130;
-- commit;

alter table plan_tasks add column backlog_cursor jsonb;
