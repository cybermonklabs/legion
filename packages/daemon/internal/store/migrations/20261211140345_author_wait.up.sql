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
-- step_starts.author_decision is the authorship decision and reason a start keeps on the run it
-- inserts (record.Run.Author, record.RunStart.Author, record.Postgres.StartRun): nullable jsonb
-- with no default other than null. It holds the step's position, the place's highest start count
-- before this start (across generations), the candidate claim, the fence digest
-- (record.AuthorshipFence), the default-branch commit the comparisons used, the verdict, its
-- reason and the moment it was decided (record.AuthorDecision). A restart or owed entry inserts
-- no run and keeps that run's decision; a new start decides again. No later write changes it.
-- plan_tasks.author_decision is only the hand-off from the read to that start
-- (record.PlanTask.AuthorDecision, record.Postgres.SetAuthorDecision), the same nullable jsonb
-- shape with no default other than null. CarryPlan drops the hand-off at a new generation.
-- Neither column back-fills anything: every task and run the upgrade finds reads null.
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack), run
-- with every daemon using this database stopped and before pinning an earlier image, through
-- PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1, using a password-free URL.
-- An earlier release names every column it writes and reads of plan_tasks (PutPlan, CarryPlan,
-- planTaskColumns) and step_starts (insertRun, runColumns), so the added nullable columns break
-- none of its SQL. Its plan_tasks_step_wait_check and its SetStepWait take only its own words,
-- though, and no fact of it ends a wait for 'author'. It holds kind 'step_author' in no lane, so
-- it leaves such a row queued and runs nothing for it. The way back clears each 'author' wait to
-- '' with a null step_wait_since: such a step becomes a plain running step at its place whose
-- start was never delivered, and its owner restarts it with the earlier image's backward-move or
-- retry path. It deletes every outbox row of kind 'step_author', drops
-- plan_tasks.author_decision and step_starts.author_decision, restores plan_tasks_step_wait_check
-- to ('', 'join', 'agent', 'attestation') and deletes this migration's version row. Each statement
-- is guarded so it runs again with no error, also after ways back that dropped plan_tasks,
-- step_wait or step_starts. Run this way back in its place in the reverse of the store's recorded
-- application order ("The ways back a rollback runs" in docs/kubernetes.md), only where recorded
-- and absent from the destination release, before 20261206214137_task_attestations narrows
-- plan_tasks_step_wait_check further.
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
-- alter table if exists step_starts drop column if exists author_decision;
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
alter table step_starts add column author_decision jsonb;
