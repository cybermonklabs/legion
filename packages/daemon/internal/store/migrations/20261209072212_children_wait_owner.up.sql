-- 20261209072212_children_wait_owner.up.sql — an issue's wait on its open children names the task whose start it holds.
--
-- This migration follows 20261208231848_step_run_waits. It changes neither that migration nor
-- 20261207052831_step_runs. issues.children_wait_owner is the name of the one task of the issue's
-- plan whose start the issue's existing wait on its open Dispatch children holds
-- (record.ChildrenWait.Owner). The row's own key and generation qualify that name when the daemon
-- reads the row (record's scanIssue), so the column stores no second generation, and it is no copy
-- of anything of the task: the start, the task text, the reason, the moment, the children and the
-- re-admission stay the wait's own columns, the issue's alone. children_wait_task keeps the text
-- the held start gives its worker, as it did; it names no task and is no key. The daemon writes the
-- owner beside the wait and clears it with the wait (record.Issue.SetChildrenWait), and each move
-- that opens a generation of the issue clears both, so no task of another generation, or of the
-- same name in a later version of the plan, takes the wait.
--
-- The check issues_children_wait_shape changes with it. A wait's start, task, reason, moment and
-- owner are set together or are all null, and its children are null with no wait; an issue in
-- awaiting_children holds a wait and no held_from. The wait no longer ties the issue to that
-- phase: while its owner waits, another task of its plan can run, and the issue stands where that
-- work puts it (workflow's derivedStanding); it stands in awaiting_children once no other task runs.
--
-- The fill names the owner of each wait the store holds: the one task of the issue's plan at the
-- issue's generation, finished tasks counted, which is the task of a plan of one task or the task
-- default that 20261207052831_step_runs wrote for a run with no plan rows. Every release before
-- this one held a wait for a run of one task. A wait whose issue's generation holds no task, or
-- more than one, names no task the store can prove to be its owner, so the migration stops before
-- it writes anything, naming the issue. With the release before running, let the issue's open
-- children finish, so its return sends the start the wait holds, or take the issue out of the
-- workflow with a person's Dispatch status, such as backlog, which its project's daemon writes
-- done; either clears the wait. Then upgrade again.
--
-- The release before names children_wait_owner in no statement: its inserts leave it null and its
-- upserts leave it as it stands, which the new check refuses beside a wait it writes, so every
-- daemon of the database moves past this migration together, in either direction. There is no down
-- file. The way back is the transaction that ends this header (migrations.WayBack), run with every
-- daemon on the database stopped, through psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1, after
-- 20261210084214_legacy_reviewer_runs and before 20261208231848_step_run_waits and
-- 20261207052831_step_runs, each only where recorded and absent from the destination release.
-- Follow docs/rollbacks/20261207052831_step_runs.md#release-rollback-order: finish this release
-- before older main releases, including 20261208143936_step_commits. It first checks every
-- wait the store holds against what the release before can read, before it changes anything: the
-- issue stands in awaiting_children with no held_from, and its generation holds exactly one task,
-- finished tasks counted, and that task is the wait's owner. A wait beside another task's work, and
-- a wait of a plan of several tasks whose other tasks have already finished, are neither, since the
-- release before would read the wait as every running task's at its start and could not name its
-- owner again on the roll forward: the way back stops, naming the issue, and keeps every row. With
-- this release running, let the issue's open children finish, so its return sends the owner its
-- start, or let its architect stop the owner while another task of the issue runs (stop_task),
-- which clears the wait, or take the issue out of the workflow with a person's Dispatch status;
-- then run the way back again. A store that passes gets back the check
-- 20261114232555_awaiting_children wrote, word for word, loses the column and this migration's
-- version row, and keeps every wait whole. The roll forward names each owner again from the one
-- task of its generation, and copies nothing of the start, the text or the reason. Each statement
-- runs again with no error, so a second way back before any roll forward leaves the store as the
-- first left it.
--
-- begin;
-- do $$
-- declare
--   found_issue text;
--   found_generation bigint;
--   found_phase text;
--   found_tasks bigint;
-- begin
--   if exists (select 1 from information_schema.columns where table_schema = current_schema() and table_name = 'issues'
--       and column_name = 'children_wait_owner') then
--     select i.key, i.generation, i.phase, (select count(*) from plan_tasks t where t.issue = i.key and t.generation = i.generation)
--       into found_issue, found_generation, found_phase, found_tasks
--       from issues i
--       where i.children_wait_start is not null
--         and (i.phase <> 'awaiting_children' or i.held_from is not null
--           or (select count(*) from plan_tasks t where t.issue = i.key and t.generation = i.generation) <> 1
--           or not exists (select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation
--             and t.task = i.children_wait_owner))
--       order by i.key limit 1;
--     if found then
--       raise exception 'issue % at generation % waits on its open Dispatch children in %, with % tasks at that generation, and the release before reads a wait only in awaiting_children for its one task: let its open children finish, stop the owner of its wait while another task runs, or take the issue out of the workflow, then run this way back again',
--         found_issue, found_generation, found_phase, found_tasks;
--     end if;
--   end if;
-- end
-- $$;
-- alter table issues drop constraint if exists issues_children_wait_shape;
-- alter table issues add constraint issues_children_wait_shape check (
--   case when phase = 'awaiting_children'
--     then children_wait_start is not null and children_wait_task is not null
--       and children_wait_reason is not null and children_wait_since is not null
--       and held_from is null
--     else children_wait_start is null and children_wait_task is null
--       and children_wait_reason is null and children_wait_since is null
--       and children_wait_children is null
--   end);
-- alter table issues drop column if exists children_wait_owner;
-- delete from schema_version where version = 20261209072212;
-- commit;
do $$
declare
  found_issue text;
  found_generation bigint;
  found_tasks bigint;
begin
  select i.key, i.generation, (select count(*) from plan_tasks t where t.issue = i.key and t.generation = i.generation)
    into found_issue, found_generation, found_tasks
    from issues i
    where i.children_wait_start is not null
      and (select count(*) from plan_tasks t where t.issue = i.key and t.generation = i.generation) <> 1
    order by i.key limit 1;
  if found then
    raise exception 'issue % at generation % waits on its open Dispatch children, and its plan at that generation holds % tasks, so no one task is the owner of that wait (issues.children_wait_owner): with the release before running, let its open children finish, so its return sends the start the wait holds, or take the issue out of the workflow with a person''s Dispatch status, such as backlog, which its project''s daemon writes done; either clears the wait. Then upgrade again',
      found_issue, found_generation, found_tasks;
  end if;
end
$$;

alter table issues add column children_wait_owner text check (children_wait_owner <> '');

update issues i set children_wait_owner = t.task
from plan_tasks t
where i.children_wait_start is not null and t.issue = i.key and t.generation = i.generation;

alter table issues drop constraint issues_children_wait_shape,
  add constraint issues_children_wait_shape check (
    (children_wait_task is null) = (children_wait_start is null)
    and (children_wait_reason is null) = (children_wait_start is null)
    and (children_wait_since is null) = (children_wait_start is null)
    and (children_wait_owner is null) = (children_wait_start is null)
    and (children_wait_start is not null or children_wait_children is null)
    and (phase <> 'awaiting_children' or children_wait_start is not null and held_from is null));
