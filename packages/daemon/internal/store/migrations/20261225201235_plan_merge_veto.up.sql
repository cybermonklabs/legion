-- Keep stored vetoes when plan_tasks survives a rollback. Older rollback steps can
-- drop the table, so clear this migration's version to restore the column on roll-forward.
--
-- Older daemons resume a saved start through its join wait.
--
-- update plan_tasks set step_wait = 'join', start_reason = ''
--   where step_wait = 'preparation';
-- alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
-- alter table plan_tasks add constraint plan_tasks_step_wait_check
--   check (step_wait in ('', 'join', 'agent', 'attestation', 'verifying'));
-- delete from schema_version where version = 20261225201235;
alter table plan_tasks add column if not exists merge_veto boolean not null default false;
alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
alter table plan_tasks add constraint plan_tasks_step_wait_check
  check (step_wait in ('', 'join', 'agent', 'attestation', 'verifying', 'preparation'));
