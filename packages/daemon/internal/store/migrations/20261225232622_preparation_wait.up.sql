-- Older daemons resume a saved start through its join wait, and they reject this release's notice
-- kind: 'task-preparation-wait' is not in record.validNoticeKinds before it, so a queued row of
-- that kind fails on every attempt there. The way back deletes it, as the join wait's way back
-- deletes its own kind (20261204062900_join_wait.up.sql).
--
-- delete from outbox where kind in ('notice', 'controller_notice')
--   and payload->>'kind' = 'task-preparation-wait';
-- update plan_tasks set step_wait = 'join', start_reason = ''
--   where step_wait = 'preparation';
-- alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
-- alter table plan_tasks add constraint plan_tasks_step_wait_check
--   check (step_wait in ('', 'join', 'agent', 'attestation', 'verifying'));
-- delete from schema_version where version = 20261225232622;
alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
alter table plan_tasks add constraint plan_tasks_step_wait_check
  check (step_wait in ('', 'join', 'agent', 'attestation', 'verifying', 'preparation'));
