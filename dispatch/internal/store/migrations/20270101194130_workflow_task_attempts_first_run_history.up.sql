-- pgmigrate:non-transactional
-- The history window groups attempts by the timeline's task ID rather than the custody slot key.
create index concurrently if not exists workflow_task_attempts_first_run_history
    on public.workflow_task_attempts (issue_key, task_id, started_at);
