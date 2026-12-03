-- 20261202074000_outbox_kinds_with_the_agent_message.up.sql — the outbox kind agent_message, the
-- answer loop's message to an agent whose claim the daemon released.
--
-- An agent_message row (record.AgentMessage) is for giving such an agent what the answer loop does
-- not answer for it: waking the claim and delivering the message once the woken session holds its
-- role (20261202073005_released_agent_messages). It runs on the role-message lane, a project's
-- pause holds it, and it holds the issue's pod (the store's idleWaitingKinds).
--
-- The outbox's kind check is one list, so it is rewritten whole naming every kind: the list of
-- 20261202072600_task_copies, its forty-one kinds in order, with agent_message added. The
-- forty-two kinds cover every outbox lane (record.LaneKinds) and the close wait's close_read,
-- close_wait_publish and merge_read. Migrate applies every unrecorded migration in version
-- order. This version stands above 20261202072600 and every earlier kind list, none of which
-- names agent_message. It must still name every kind of 20261202072600's list, including
-- task_branch, project_controller_publish, retro_bound and the three state kinds (state_change,
-- state_admission, state_boot). A database main's release migrated can hold a queued row of each
-- kind. If this list omits one, ADD CONSTRAINT fails on that row (SQLSTATE 23514) and Migrate
-- fails with it (store's TestADatabaseAtMainsNewestMigrationTakesTheAnswerLoopsMigrations).
-- The list does not name merge_holds_changed, which main's release no longer queues or decodes.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped and before the
-- release before starts, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1 (docs/kubernetes.md, "Reaching the daemon's database by hand"). The check the
-- release before stands on is 20261202072600's: it writes and runs no agent_message row, since it
-- puts the kind in no lane and its outbox runs a row only on the lane of its kind (record's
-- UnfinishedLanes leaves out a kind no lane holds). The way back deletes each queued
-- agent_message row, restores the forty-one-kind check from 20261202072600 (keeping queued
-- task_branch and project_controller_publish rows), and deletes this version's row.
-- Run the ways back in descending version order, where recorded and going past each version.
-- First, run the way back of 20261203030000_merged_into_issue_base from its header.
-- Next, run the way back of 20261202160500_branch_refusals from its header.
-- Then run the way back of 20261202074000 below.
-- To go further back, run the ways back of 20261202072700_pull_requests_by_task,
-- 20261202072600_task_copies, 20261201223438_merged_new_work and 20261201223437_done_by_checks
-- in that order, as their headers and docs/kubernetes.md say.
-- To roll back past 20261129041016_drop_merge_holds or 20261126164240_run_retros, then follow
-- "Rolling back or recovering controller publication" in docs/kubernetes.md: with publishers
-- stopped, delete every queued project_controller_publish row, drop the partial unique index
-- and delete 20261201022639's version row before running the older rollback steps.
-- Roll-forward reapplies any removed versions in order. This file writes the last kind check.
-- It drops the check it finds and adds its own, so it can run again over any check.
-- The way back discards each queued agent_message row, a message to a released agent that the
-- roll forward does not deliver. The release that adds this migration queues none, since nothing
-- in it starts the answer loop. The outbox holds the rows of every project that shares the
-- database, so every daemon of one database moves back, and forward, together.
--
-- begin;
-- delete from outbox where kind = 'agent_message';
-- alter table outbox drop constraint if exists outbox_kind_check;
-- alter table outbox add constraint outbox_kind_check check (kind in (
--   'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
--   'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
--   'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
--   'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
--   'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
--   'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
--   'state_change', 'state_admission', 'state_boot', 'retro_bound', 'project_controller_publish',
--   'close_read', 'close_wait_publish', 'merge_read', 'task_branch'));
-- delete from schema_version where version = 20261202074000;
-- commit;
alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'state_change', 'state_admission', 'state_boot', 'retro_bound', 'project_controller_publish',
  'close_read', 'close_wait_publish', 'merge_read', 'task_branch', 'agent_message'));
