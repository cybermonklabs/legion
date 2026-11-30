-- 20261130080806_outbox_kinds_after_the_merge_holds.up.sql — the outbox's kind check once more,
-- above main's removal of the project merge holds (20261129041016, #6207) and main's pull request
-- conflict notice (20261129140936, #6233), with main's list of 20261129041016 and
-- dispatch://INFRA-4730's retention_end.
--
-- The check is one list, so the migration that sets it names every kind: thirty-seven, the
-- thirty-six of main's 20261129041016_drop_merge_holds (the list of 20261126164240_run_retros with
-- merge_holds_changed taken out) and dispatch://INFRA-4730's retention_end. The same thirty-seven
-- kinds stand in 20261129041016_drop_merge_holds on this branch (its header says why).
--
-- Migrate applies every unrecorded migration in version order, so of the lists a database has not
-- recorded, the one with the highest version is applied last. On a fresh database, this migration
-- runs last and leaves this thirty-seven-kind list. On a database main migrated at 73fb109d, which
-- already recorded 20261129041016 and 20261129140936 and lacks dispatch://INFRA-4730's migrations,
-- the upgrade applies 20261122154645 and 20261128030241 (both of which name merge_holds_changed so
-- earlier upgrades pass) and then this migration last, so that database ends with this
-- thirty-seven-kind list as well: retention_end admitted and merge_holds_changed refused. On a
-- database a build of this branch migrated before this merge, which already recorded 20261128030241
-- and 20261129055642, the upgrade applies 20261129041016 (which deletes any merge_holds_changed row
-- and keeps retention_end), 20261129140936, and then this migration last, leaving the same
-- thirty-seven-kind list.
--
-- Its version is what the merge needs beside the list. The store reports its schema version as the
-- newest migration it recorded (store.SchemaVersion), which each boot's state event carries
-- (stateevent.Boot), and Dispatch reads a daemon whole at a boot whose schema version differs from
-- the one it read last (its state intake's movesSchema). A database main migrated at 73fb109d
-- records 20261129140936_pull_request_conflict_notice as its newest, above this branch's earlier
-- 20261128030241 and 20261129055642. Standing above 20261129140936 makes this version the schema
-- version the first boot announces on every database this release upgrades, so Dispatch reads the
-- daemon whole on that boot and holds the chain's trees (record.ObservedTrees, R22 of
-- dispatch://INFRA-3320) from then on.
--
-- It carries no way back: main's release at 73fb109d writes no kind this list leaves out. A
-- rollback to that release keeps this version recorded, so the earlier daemon's boot announces
-- 20261130080806 still and Dispatch reads it whole at no boot; the guide's way back says how its
-- trees are read again (docs/kubernetes.md, "Rolling back the release that stores no tree").
alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'retention_end', 'state_change', 'state_admission', 'state_boot', 'retro_bound'));
