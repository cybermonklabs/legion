-- 20261222043544_task_merger_debts.up.sql — each task that merges owes its own merger's completion,
-- and a merger's start held for its agent keeps the owner's sign-off it was owed.
--
-- A plan can merge several tasks, each by its own merge. Each taken merge owes its merger's
-- completion on its own (the workflow core's MergerDebt): plan_tasks.merger_owed_entry is the entry
-- of the merger's run whose completion the task's taken merge still owes, 0 for none, and the
-- completion of one merge clears no other's. issues.merger_completion_owed stays, written true
-- while any task of the issue's generation owes one (record.Store.SetMergerOwed), so a reader of the
-- issue-wide wait reads it as before. The migration gives each issue that owes its merger's
-- completion now the debt on the one task of that generation with a merge run in step_starts, at
-- that run's highest entry: before this release only one task of a plan merged.
--
-- A merge reserves its merger's agent, so a merger's start can wait for a merge before it to
-- release that agent. The start waits with the rest of the kept start on the task's row
-- (record.WaitedStart), and plan_tasks.start_after_sign_off keeps the owner's sign-off mark that
-- start was owed (record.WaitedStart.AfterSignOff), so the start after the wait carries it. Every
-- move and every stop of the task clears it with the rest of the kept start, and no carry to a next
-- change copies it: the sign-off was of the generation it was given in.
--
-- Way back, with every daemon sharing this database stopped: the release before names neither
-- column, and reads issues.merger_completion_owed, which this release keeps written, so it waits on
-- the issue-wide mark, true until the last debt of the generation is cleared. A merger's start that
-- waits for its agent at the rollback starts without its sign-off mark. The way back drops both
-- columns and deletes this migration's row; each statement runs again with no error where the column
-- or the table is gone.
--
-- begin;
-- alter table if exists plan_tasks drop column if exists merger_owed_entry, drop column if exists start_after_sign_off;
-- delete from schema_version where version = 20261222043544;
-- commit;
alter table plan_tasks add column merger_owed_entry bigint not null default 0 check (merger_owed_entry >= 0),
  add column start_after_sign_off boolean not null default false;

update plan_tasks t set merger_owed_entry = m.entry
from issues i, (select s.issue, s.generation, s.task, max(s.entry) as entry from step_starts s
  where s.kind = 'merge' group by s.issue, s.generation, s.task) m
where i.key = t.issue and i.generation = t.generation and i.merger_completion_owed
  and m.issue = t.issue and m.generation = t.generation and m.task = t.task and m.entry > 0;
