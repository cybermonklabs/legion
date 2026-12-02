-- 20261128030241_outbox_kinds_after_the_state_events.up.sql — the outbox's kind check once more,
-- above dispatch://INFRA-3931's state events (20261126163320), dispatch://INFRA-5602's run retros
-- (20261126164240, #5630), dispatch://INFRA-3144's claim left (20261127193428, #5908) and
-- dispatch://INFRA-6065's design gate verdict (20261127204213, #5919), with the
-- kinds of every list below it: the merge's union of main's state events and retro bound and
-- dispatch://INFRA-4730's retention end.
--
-- The check is one list, so the migration that sets it names every kind: forty-three, the
-- thirty-seven of main's 20261126164240_run_retros, its three state kinds (state_change,
-- state_admission, state_boot), merge_holds_changed and retro_bound among them, with
-- dispatch://INFRA-4730's retention_end, main's later project_controller_publish
-- (20261201022639, #6622) and main's later close_read, close_wait_publish and merge_read
-- (20261201223437 and 20261201223438, #6610), and task_branch (20261202072600, #6144) added.
-- 20261122154645_issue_facts, below it, names these same kinds,
-- kind by kind (its header says why). None of main's 20261126110259, 20261126163320 and
-- 20261126164240_run_retros, which this branch leaves as main wrote them, names retention_end,
-- and the first two name no retro_bound either. This file stands above them all, so on every
-- database that applies it the check stands as this list once it is applied. A row of any of
-- main's kinds pending at the upgrade is kept through each of them: the constraint validates
-- every row the table holds, and a kind left out would fail the upgrade over its pending row. A
-- database main migrated at or after 20261201022639 can hold a project_controller_publish row,
-- which a broker-enabled daemon queues at each boot and which waits while Dispatch serves no
-- route for it, and this file is applied after that migration there, so it names that kind too.
-- The check of a database main migrated at or after 20261201223438 admits a close_read, a
-- close_wait_publish and a merge_read row, and this file is applied after both of main's
-- migrations there, so it names the three kinds as well. The same applies to task_branch on
-- databases that already recorded 20261202072600.
-- No retention_end row is pending when one of main's three is applied: a database
-- main migrated at or after its version recorded it before dispatch://INFRA-4730's migrations and
-- never applies it again, and one main migrated at an earlier release applies it in the same boot
-- as 20261122154645 and this file, before the daemon queues any. No deployment runs a build of
-- this branch, so a database such a build migrated is a scratch database.
-- 20261127193428_claim_left writes no kind (it adds issues.claim_left alone), and neither does
-- 20261127204213_design_gate_verdict (it adds the verdict's columns to design_gates and the table
-- design_gate_verdict_boots), so this list is the same above them as it was above 20261126164240.
--
-- Its version is what the merge needs beside the list. Migrate applies every migration a database
-- has not recorded, below its newest version as above it (store.Migrate), and the store reports
-- its schema version as the newest it recorded (store.SchemaVersion), which each boot's state
-- event carries (stateevent.Boot). A database main migrated at #5919 records
-- 20261127204213_design_gate_verdict as its newest, and dispatch://INFRA-4730's migrations stand
-- below it, so without a version above it the first boot of the merge would announce the schema
-- version the earlier daemon announced; this version stood above 20261127204213 for that reason.
-- Main's 20261129041016_drop_merge_holds, 20261129140936_pull_request_conflict_notice,
-- 20261201022639_project_controller_publish, 20261201223437_done_by_checks and
-- 20261201223438_merged_new_work and 20261202072600_task_copies now stand above this version and
-- 20261129055642_idle_release_declines_work_key.
-- 20261202111609_outbox_kinds_after_the_merge_holds stands above all of them: it writes the final
-- kind check without merge_holds_changed and with retention_end, project_controller_publish,
-- the three kinds of the close and task_branch,
-- and is the schema version the first boot announces. Dispatch reads a daemon whole at a boot
-- whose schema version differs from
-- the one it read last (its state intake's movesSchema), and at no other boot. The earlier
-- daemon's state events named each issue's tree as its record stored it; this release names the
-- tree the Dispatch chain gives (record.ObservedTrees, R22 of dispatch://INFRA-3320), so the first
-- boot still reads whole on every database it upgrades, and Dispatch then holds the chain's trees
-- from that read on.
--
-- It carries no way back: the earlier release writes no kind this list leaves out. A rollback to
-- that release keeps this version, 20261129055642 and 20261202111609 recorded, so the earlier
-- daemon's boot announces 20261202111609 still and Dispatch reads it whole at no boot; the guide's
-- way back says how its trees are read again (docs/kubernetes.md, "Rolling back the release that
-- stores no tree").
alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'merge_holds_changed', 'retention_end', 'state_change', 'state_admission', 'state_boot',
  'retro_bound', 'project_controller_publish', 'close_read', 'close_wait_publish', 'merge_read',
  'task_branch'));
