alter table pending_task_deliveries add column prompt_reason text not null default '';
alter table issue_releases add column worker_sessions jsonb not null default '{}'::jsonb;
