-- 20261218093114_returned_wait.up.sql — the wait of an attester for the inputs its failure
-- returned, apart from the wait of a task at its merge's gate.
--
-- plan_tasks.step_wait takes a fifth word, 'returned' (record.StepWaitReturned). Until this
-- release both waits were 'attestation': a task whose last step passed and whose move into its
-- merge the gate holds (workflow's mergeAttested), and an attester whose failure sent the inputs
-- it failed back to their implementers (workflow's returnAttested). A release in which several
-- tasks of a plan merge reads the first as a pass for the tasks that read that task
-- (record.StoredPlan.GatedPassed, INFRA-3570's R12 and R13): with one word, an attester waiting
-- for work it returned would read as a task that passed, and a task that needs it would join its
-- unfinished work. Each other reader of the wait reads both words (record.StepWait's
-- WaitsAttestation).
--
-- The upgrade gives the new word to each running task that waits 'attestation' and whose row at
-- its own place failed: a verdict of fail, or a review that asked for changes. That is the state
-- returnAttested leaves and no other: the gate's wait is written only where the task's last step
-- passed. phases holds one row for each role and step of the issue's current run, so the move
-- reads the tasks of that run alone.
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack),
-- run with every daemon of the database stopped and before the earlier image is pinned. The
-- earlier release reads one word for both waits, so the way back maps every 'returned' back to
-- 'attestation' and writes the check without the new word; the row that was returned then reads
-- again as a task at its gate, as that release reads it. Each statement runs again with no error,
-- where step_wait is gone (the way back of 20261204000200 drops it) and where plan_tasks itself is
-- gone (the way back of 20261117034837 drops it), so it runs in each project's session of a
-- rollback past those migrations too. Run this way back in the reverse of the store's recorded
-- application order ("The ways back a rollback runs" in docs/kubernetes.md), only where recorded
-- and absent from the destination release.
--
-- begin;
-- do $$ begin
--   if exists (select 1 from pg_attribute where attrelid = to_regclass('plan_tasks') and attname = 'step_wait' and not attisdropped) then
--     update plan_tasks set step_wait = 'attestation' where step_wait = 'returned';
--     alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
--     alter table plan_tasks add constraint plan_tasks_step_wait_check check (step_wait in ('', 'join', 'agent', 'attestation'));
--   end if;
-- end $$;
-- delete from schema_version where version = 20261218093114;
-- commit;
do $$ begin
  if exists (select 1 from pg_attribute where attrelid = 'plan_tasks'::regclass and attname = 'step_wait' and not attisdropped) then
    alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
    alter table plan_tasks add constraint plan_tasks_step_wait_check
      check (step_wait in ('', 'join', 'agent', 'attestation', 'returned'));
    update plan_tasks t set step_wait = 'returned'
      from phases p, issues i
      where t.step_wait = 'attestation' and t.state = 'running'
        and i.key = t.issue and i.generation = t.generation
        and p.issue = t.issue and p.step_task = t.task and p.step_place = t.position
        and (p.verdict = 'fail' or p.decision->>'state' = 'changes_requested');
  end if;
end $$;
