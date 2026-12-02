-- 20261202111609_outbox_kinds_after_the_merge_holds.up.sql — the outbox's final kind check,
-- above main's 20261202072600_task_copies (#6144). It takes that list with retention_end
-- added and merge_holds_changed omitted, which main's 20261129041016 already removed.
--
-- Migrate runs every unrecorded migration in version order. A database main migrated at
-- cef0916a has already recorded the task copies' migration and may hold a task_branch row.
-- The earlier branch rewrites (20261122154645 and 20261128030241) admit that kind and
-- the others main admits, since adding the constraint validates every pending row.
-- On a fresh database, or one main migrated before the task copies, main's unrecorded
-- rewrites run before this one, before the daemon can queue a retention_end row.
--
-- The first boot announces this version, which is above every main migration. Dispatch reads
-- the daemon whole because the schema version changed, and now reads the tree that the Dispatch
-- chain gives instead of one recorded by the daemon (record.ObservedTrees, INFRA-3320 R22).
--
-- It carries no way back. A rollback to main keeps this version recorded. The guide's "Rolling
-- back the release that stores no tree" section explains how to make Dispatch read its trees
-- again even though the schema version announced at boot stays unchanged.
alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'retention_end', 'state_change', 'state_admission', 'state_boot', 'retro_bound',
  'project_controller_publish', 'close_read', 'close_wait_publish', 'merge_read', 'task_branch'));
