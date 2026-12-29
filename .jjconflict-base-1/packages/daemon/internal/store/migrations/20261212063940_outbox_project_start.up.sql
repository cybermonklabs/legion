-- Index queued supervise starts by project and issue for the slot-holder read.
-- Run the way back with every daemon sharing the database stopped.
--
-- begin;
-- drop index if exists outbox_project_start;
-- delete from schema_version where version = 20261212063940;
-- commit;
create index outbox_project_start on outbox (project, issue)
  where kind = 'supervise' and payload->>'op' = 'start';
