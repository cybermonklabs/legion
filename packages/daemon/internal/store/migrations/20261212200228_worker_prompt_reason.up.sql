-- Keep a delivery's prompt reason and the sessions a release suspended until it is recorded.
-- A release before these columns does not publish worker events.
--
-- begin;
-- alter table issue_releases drop column if exists worker_sessions;
-- alter table pending_task_deliveries drop column if exists prompt_reason;
-- delete from schema_version where version = 20261212200228;
-- commit;
alter table pending_task_deliveries add column prompt_reason text not null default '';
alter table issue_releases add column worker_sessions jsonb not null default '{}'::jsonb;
