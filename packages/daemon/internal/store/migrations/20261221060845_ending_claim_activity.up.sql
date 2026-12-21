-- An observed process end can be overturned. Keep the old report apart from live activity
-- until the process is let go, for the teardown notice or for a verdict that finds it alive.
--
-- Way back with the daemon stopped:
--
-- begin;
-- alter table claims drop column if exists ending_activity;
-- delete from schema_version where version = 20261221060845;
-- commit;
alter table claims add column ending_activity jsonb;
