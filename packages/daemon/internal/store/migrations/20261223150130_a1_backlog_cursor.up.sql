-- The legacy A1 leave marks tasks left. Keep their state before this one kind of stop so the
-- next Dispatch epoch can copy their cursors without reviving any old claim or wait.
alter table plan_tasks add column backlog_cursor jsonb;
