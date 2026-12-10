-- 20261202072600_task_copies.up.sql — the branch of each task of a plan, the needs whose join
-- GitHub refused, the names a generation gave to its tasks, and the outbox kind that makes a task's
-- branch on GitHub (task_branch).
--
-- plan_tasks.branch is the GitHub branch of the task (record.PlanTask.Branch), written once, when
-- the task first starts (record's AssignTaskBranch): legion/<KEY> for the first task of the
-- generation to start, legion/<KEY>.<slug> for each other. '' reads as legion/<KEY>
-- (record.PlanTask.BranchOf), which is the branch of every task the upgrade finds, since no release
-- before this one gave a task a branch of its own. plan_tasks.join_conflicts is the id of each need
-- of the task whose merge into the branch its join is made on (the task's branch, or its join
-- branch where it needs several tasks) GitHub refused as a conflict, which the task's first step
-- joins by hand (record's SetJoinResult); each join writes it again.
--
-- plan_branches is each branch name a generation of an issue gave to one of its tasks. GitHub keeps
-- a branch and its commits after the task that held it was stopped and a later version removed it,
-- so a name given is never given to another task of the generation, and the deleted task's row
-- cannot say it was given. plan_branches.one_task says the generation gave the name to the task of
-- a plan that held that task alone: a generation that gave each of its names so gives the issue's
-- branch again to the one task of its plan, the task a later version of a plan of one task gives in
-- place of its stopped task, as every release before this one did. Only record's AssignTaskBranch
-- reads the table, and a carried CarryPlan copies it; it names no task, so a task's branch has one
-- place, plan_tasks.branch.
--
-- This file writes one row of plan_branches for each issue and generation whose plan holds a task
-- row: legion/<KEY> (claim.IssueBranch), with one_task true, as for a plan of one task. A task of
-- the release before worked on the issue's branch and its pull request with no branch on its row,
-- and the release before took no plan of several tasks. Once a later version removes that task, its
-- row is gone, and this row still says the generation gave the issue's branch: a later version of
-- several tasks gives none of them that branch, which holds the removed task's commits and its open
-- pull request, and a later version of one task gives it to that task, as every release before
-- this one did.
--
-- The check is one list, so this migration names every kind, as 20261201223438_merged_new_work
-- did: its forty kinds, in its order, close_read, close_wait_publish and merge_read among them,
-- and then task_branch, forty-one in all. Its version stands above 20261201223438, the newest
-- migration before it that writes the list, so on any database this list is the last word: Migrate
-- applies every unrecorded migration in version order, and at a lower version that list, which
-- does not name task_branch, would be applied after this one and refuse the kind. A list here
-- that left out one of 20261201223438's kinds would refuse every row of that kind the daemon
-- queues, and fail the upgrade of a database that holds one pending. No start of a role waits for
-- a task_branch row (record's outboxInOrder waits for issue_branch alone).
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack), run
-- with every daemon of the database stopped and before the earlier image is pinned, through psql
-- '<postgres_dsn>' -X -v ON_ERROR_STOP=1: outbox, plan_tasks and plan_branches hold the rows of
-- every project that shares the database. It deletes each task_branch row first, since the earlier
-- release decodes no such row and the check written again without the kind refuses it. It then
-- writes the check again as 20261201223438 wrote it, which keeps every other kind admitted, drops
-- the two columns where plan_tasks still stands and the table, and deletes this migration's row.
-- A rollback past 20261201223438_merged_new_work or 20261201223437_done_by_checks runs this
-- transaction before the way back of either: the ways back of a rollback run newest first, and
-- each of theirs writes the check again without task_branch.
--
-- The release before this one names each column of plan_tasks in every statement it runs (its
-- record's PutPlan, CarryPlan and planTaskColumns) and names neither plan_branches nor task_branch,
-- so it boots after the transaction, and with the columns and the table dropped and the row
-- deleted, store.apply runs this file again at the roll forward: each task it finds reads the
-- issue's own branch, and each generation whose plan holds a task has given that branch, as for a
-- plan of one task, and no other name. What the way back costs is the branch of each task that
-- started on a branch of its own, whose next step after the roll forward works on the issue's
-- branch, the other names each generation gave, and whether it gave the issue's branch in a plan of
-- several tasks, so a task that starts after the roll forward can take the name of a task a later
-- version removed before the rollback. While every plan holds one task, no task takes a branch of
-- its own and the issue's branch is every task's, so the way back costs nothing then.
-- First follow docs/rollbacks/20261207052831_step_runs.md#release-rollback-order, from
-- 20261210084214_legacy_reviewer_runs through 20261204062900_join_wait, then the newer main
-- releases' ways back. Run each only where recorded and absent from the destination release.
--
-- begin;
-- delete from outbox where kind = 'task_branch';
-- alter table outbox drop constraint if exists outbox_kind_check;
-- alter table outbox add constraint outbox_kind_check check (kind in (
--   'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
--   'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
--   'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
--   'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
--   'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
--   'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
--   'state_change', 'state_admission', 'state_boot', 'retro_bound', 'project_controller_publish',
--   'close_read', 'close_wait_publish', 'merge_read'));
-- alter table if exists plan_tasks drop column if exists branch, drop column if exists join_conflicts;
-- drop table if exists plan_branches;
-- delete from schema_version where version = 20261202072600;
-- commit;
alter table plan_tasks add column branch text not null default '',
  add column join_conflicts text[] not null default '{}';

create table plan_branches (
  issue text not null,
  generation bigint not null,
  branch text not null,
  one_task boolean not null default false,
  primary key (issue, generation, branch)
);

insert into plan_branches (issue, generation, branch, one_task)
  select distinct issue, generation, 'legion/' || issue, true from plan_tasks;

alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'state_change', 'state_admission', 'state_boot', 'retro_bound', 'project_controller_publish',
  'close_read', 'close_wait_publish', 'merge_read', 'task_branch'));
