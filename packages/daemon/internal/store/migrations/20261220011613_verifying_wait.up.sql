-- 20261220011613_verifying_wait.up.sql — a passed task waits for the verifying of another.
--
-- plan_tasks.step_wait takes a fifth word, 'verifying' (record.StepWaitVerifying): a passed task
-- whose rejoin the verifying of the issue's merging task holds, since nothing re-attests while a
-- task verifies. The workflow core writes it at the settle that finds the rejoin held
-- (workflow.WaitVerifying), and the next rejoin or the finish, a move, ends it.
--
-- Rollback: stop every daemon using this database, then run the block below with
-- psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1 before pinning the earlier image, which decodes no
-- such wait. It clears each verifying wait, leaving the task passed as the earlier image's settle
-- left it, and narrows the check again. Run it in its place among the ways back the store's
-- recorded application order determines ("The ways back a rollback runs" in docs/kubernetes.md),
-- only where recorded and absent from the destination release.
--
-- begin;
-- do $$ begin
--   if to_regclass('plan_tasks') is not null and exists (select 1 from pg_attribute
--       where attrelid = to_regclass('plan_tasks') and attname = 'step_wait' and not attisdropped) then
--     update plan_tasks set step_wait = '', step_wait_since = null where step_wait = 'verifying';
--     alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
--     alter table plan_tasks add constraint plan_tasks_step_wait_check check (step_wait in ('', 'join', 'agent', 'attestation'));
--   end if;
-- end $$;
-- delete from schema_version where version = 20261220011613;
-- commit;
do $$ begin
  if exists (select 1 from pg_attribute where attrelid = 'plan_tasks'::regclass and attname = 'step_wait' and not attisdropped) then
    alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
    alter table plan_tasks add constraint plan_tasks_step_wait_check
      check (step_wait in ('', 'join', 'agent', 'attestation', 'verifying'));
  end if;
end $$;
