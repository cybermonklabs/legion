-- 20261221051920_verifying_wait.up.sql — a held task waits for the verifying of another.
--
-- plan_tasks.step_wait takes a fifth word, 'verifying' (record.StepWaitVerifying): a passed task,
-- or a running task that waited for its attestation, whose rejoin or return the verifying of the
-- issue's merging task holds, since nothing re-attests while a task verifies. The workflow core
-- writes it at the settle that finds the rejoin or the return held (workflow.WaitVerifying); the
-- settle that finds no task verifying gives the task back its wait, none for a passed task and
-- attestation for any other, a task held for its claim since included (workflow's
-- releaseVerifying), and the rejoin, the return or the finish that follows ends it.
--
-- Rollback: stop every daemon using this database, then run the block below with
-- psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 before pinning the earlier image, which never writes
-- such a wait and does not settle a task that holds one. It gives each verifying wait back as the
-- earlier image's settle left it: a running task, and a task held while it ran, wait for their
-- attestation again, from the moment the verifying wait began, and a passed task waits for nothing;
-- then it narrows the check again.
-- Run it in its place among the ways back the store's recorded application order determines ("The
-- ways back a rollback runs" in docs/kubernetes/the-ways-back-a-rollback-runs.md), only where
-- recorded and absent from the destination release.
--
-- begin;
-- do $$ begin
--   if to_regclass('plan_tasks') is not null and exists (select 1 from pg_attribute
--       where attrelid = to_regclass('plan_tasks') and attname = 'step_wait' and not attisdropped) then
--     update plan_tasks set step_wait = 'attestation' where step_wait = 'verifying' and state in ('running', 'held');
--     update plan_tasks set step_wait = '', step_wait_since = null where step_wait = 'verifying';
--     alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
--     alter table plan_tasks add constraint plan_tasks_step_wait_check check (step_wait in ('', 'join', 'agent', 'attestation'));
--   end if;
-- end $$;
-- delete from schema_version where version = 20261221051920;
-- commit;
do $$ begin
  if exists (select 1 from pg_attribute where attrelid = 'plan_tasks'::regclass and attname = 'step_wait' and not attisdropped) then
    alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
    alter table plan_tasks add constraint plan_tasks_step_wait_check
      check (step_wait in ('', 'join', 'agent', 'attestation', 'verifying'));
  end if;
end $$;
