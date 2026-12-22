alter table plan_tasks
    add column ci_fix jsonb,
    add column ci_branch_head text not null default '',
    add column start_commit text not null default '',
    drop constraint plan_tasks_step_wait_check,
    add constraint plan_tasks_step_wait_check check (step_wait in ('', 'join', 'agent', 'attestation', 'verifying', 'ci'));

alter table pending_task_deliveries add column no_adopt boolean not null default false;

-- With the daemon stopped, a rollback must remove the new wire keys from
-- unsent rows. The previous release does not decode these fields.
-- begin;
-- update outbox set payload = payload - 'ciFix' - 'noAdopt'
--     where kind = 'supervise' and (payload ? 'ciFix' or payload ? 'noAdopt');
-- update outbox set payload = payload - 'fixCheck' where kind = 'step_record' and payload ? 'fixCheck';
-- update outbox set payload = payload - 'reason' where kind in ('merge_queue_read', 'merge_queue_removal') and payload ? 'reason';
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'ci-failed';
-- update plan_tasks set step_wait = '', step_wait_since = null where step_wait = 'ci';
-- alter table plan_tasks drop constraint plan_tasks_step_wait_check,
--     add constraint plan_tasks_step_wait_check check (step_wait in ('', 'join', 'agent', 'attestation', 'verifying'));
-- alter table plan_tasks drop column ci_fix, drop column ci_branch_head, drop column start_commit;
-- alter table pending_task_deliveries drop column no_adopt;
-- delete from schema_version where version = 20261222040539;
-- commit;
