-- 20261211140345_author_wait.up.sql — the wait of a testing or review step for its authorship
-- read and the recorded authorship decision under the root's fresh-attester rule (R24).
--
-- plan_tasks.step_wait takes a fifth word, 'author' (record.StepWaitAuthor): before a testing or
-- review step starts a new run, it checks whether its agent authored the judged change
-- (record.ScreenAuthorship, record.DecideAuthorship). Where that screen needs GitHub commit lists,
-- the step waits with 'author' while a read-only outbox operation of kind 'step_author'
-- (record.StepAuthor) reads them outside the workflow transaction and applies a fact. A step that
-- waits for its authorship read is no running step, as one that waits for its join, its agent or
-- its attestation is none (plan_tasks_step_wait_since_check holds it to a moment, and
-- plan_tasks_step_wait_check, written again here, takes the five words).
--
-- plan_tasks.author_decision is the recorded authorship decision on the task
-- (record.PlanTask.AuthorDecision, record.Postgres.SetAuthorDecision): nullable jsonb with no
-- default other than null, holding the step's position, the place's start count, the candidate
-- claim, the fence digest (record.AuthorshipFence), the default-branch commit the comparisons
-- used, the verdict, its reason and the moment it was decided. A replay or restart reuses it while
-- its fence still equals a fresh digest from the store; CarryPlan drops it so a carried run
-- decides again. It back-fills nothing: every task the upgrade finds reads null.
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack), run
-- with every daemon using this database stopped and before pinning an earlier image, through
-- PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1, using a password-free URL.
-- An earlier release names every column of plan_tasks in its statements (PutPlan, CarryPlan,
-- planTaskColumns), so the added nullable column does not break its SQL. Its
-- plan_tasks_step_wait_check and its SetStepWait take only its own words, though, and no fact of
-- it ends a wait for 'author'. It holds kind 'step_author' in no lane, so it leaves such a row
-- queued and runs nothing for it. The way back clears each 'author' wait to '' with a null
-- step_wait_since: such a step becomes a plain running step at its place whose start was never
-- delivered, and its owner restarts it with the earlier image's backward-move or retry path. It
-- deletes every outbox row of kind 'step_author', drops author_decision, restores
-- plan_tasks_step_wait_check to ('', 'join', 'agent', 'attestation') and deletes this migration's
-- version row. Each statement is guarded so it runs again with no error, and also after ways back
-- that dropped plan_tasks or step_wait. Run this way back in its place in the reverse of the
-- store's recorded application order ("The ways back a rollback runs" in docs/kubernetes.md), only
-- where recorded and absent from the destination release, before 20261206214137_task_attestations
-- narrows plan_tasks_step_wait_check further.
--
-- begin;
-- do $$
-- begin
--   if exists (select 1 from pg_attribute where attrelid = to_regclass('plan_tasks') and attname = 'step_wait' and not attisdropped) then
--     update plan_tasks set step_wait = '', step_wait_since = null where step_wait = 'author';
--     alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
--     alter table plan_tasks add constraint plan_tasks_step_wait_check check (step_wait in ('', 'join', 'agent', 'attestation'));
--   end if;
-- end
-- $$;
-- delete from outbox where kind = 'step_author';
-- alter table if exists plan_tasks drop column if exists author_decision;
-- delete from schema_version where version = 20261211140345;
-- commit;
do $$
begin
  if exists (select 1 from pg_attribute where attrelid = 'plan_tasks'::regclass and attname = 'step_wait' and not attisdropped) then
    alter table plan_tasks drop constraint if exists plan_tasks_step_wait_check;
    alter table plan_tasks add constraint plan_tasks_step_wait_check
      check (step_wait in ('', 'join', 'agent', 'attestation', 'author'));
  end if;
end
$$;
alter table plan_tasks
  add column author_decision jsonb;
