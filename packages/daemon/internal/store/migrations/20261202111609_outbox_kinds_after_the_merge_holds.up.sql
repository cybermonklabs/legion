-- 20261202111609_outbox_kinds_after_the_merge_holds.up.sql — the outbox's kind check once more,
-- above main's removal of the project merge holds (20261129041016, #6207), main's pull request
-- conflict notice (20261129140936, #6233), main's claim review launch (20261130050204, #6377),
-- main's claim start work (20261130114611, #6451), main's controller publication
-- (20261201022639 and 20261201022640, #6622) and main's done-by-checks and merged-new-work
-- migrations (20261201223437 and 20261201223438, #6610), with main's list of 20261201223438 and
-- dispatch://INFRA-4730's retention_end.
--
-- The check is one list, so the migration that sets it names every kind: forty-one, the forty of
-- main's 20261201223438_merged_new_work (the list of 20261201022639_project_controller_publish,
-- which is that of 20261129041016_drop_merge_holds with project_controller_publish, and
-- close_read, close_wait_publish and merge_read, the first two of which
-- 20261201223437_done_by_checks adds) and dispatch://INFRA-4730's retention_end. This branch
-- leaves 20261129041016, 20261201022639, 20261201223437 and 20261201223438 as main wrote them, so
-- those lists write thirty-six, thirty-seven, thirty-nine and forty kinds without retention_end,
-- and this migration, applied after them on every database, writes them with retention_end.
--
-- Migrate applies every unrecorded migration in version order, so of the lists a database has not
-- recorded, the one with the highest version is applied last. On a fresh database, this migration
-- runs last and leaves this forty-one-kind list. On a database main migrated at e95fb04f, which
-- already recorded 20261201223437 and 20261201223438 and lacks dispatch://INFRA-4730's migrations,
-- the upgrade applies 20261122154645 and 20261128030241 and then this migration last: the check
-- that database stands on admits close_read, close_wait_publish and merge_read, so both of those
-- lists name the three kinds, as they name project_controller_publish and merge_holds_changed, and
-- the upgrade passes over a pending row of each. That database ends with this forty-one-kind list
-- as well: retention_end, project_controller_publish and the three kinds of the close admitted and
-- merge_holds_changed refused. A database main migrated at an earlier release, which has not
-- recorded 20261201223437 or 20261201223438, applies 20261122154645, 20261128030241, each list of
-- main's it lacks (20261129041016, 20261201022639, 20261201223437 and 20261201223438 among them)
-- and then this migration, in one boot, before any retention_end row exists (the release before
-- queues none, and this release's daemon queues one only once Migrate has run), so none of main's
-- lists refuses a row there and this list is the last word. No deployment runs a build of this
-- branch, so a database such a build migrated is a scratch database, and this file owes it
-- nothing.
--
-- Its version is what the merge needs beside the list. The store reports its schema version as the
-- newest migration it recorded (store.SchemaVersion), which each boot's state event carries
-- (stateevent.Boot), and Dispatch reads a daemon whole at a boot whose schema version differs from
-- the one it read last (its state intake's movesSchema). A database main migrated at 73fb109d
-- records 20261129140936_pull_request_conflict_notice as its newest, one main migrated at
-- a4e7a55b records #6377's 20261130050204_claim_review_launch, one main migrated at d85a26a3
-- records #6451's 20261130114611_claim_start_work, one main migrated at 5da5c22c records
-- #6622's 20261201022640_controller_publication_revision, and one main migrated at e95fb04f
-- records #6610's 20261201223438_merged_new_work, each above this branch's earlier
-- 20261128030241 and 20261129055642. Standing above all five makes this version the schema
-- version the first boot announces on every database this release upgrades, so Dispatch reads the
-- daemon whole on that boot and holds the chain's trees (record.ObservedTrees, R22 of
-- dispatch://INFRA-3320) from then on. The merge of main e95fb04f gave this file its version for
-- that reason, above 20261201223438, and with it the list: main's two migrations write the check
-- without retention_end, and a list that stood below them would leave the kind refused on every
-- database.
--
-- It carries no way back: main's releases at 73fb109d, a4e7a55b, d85a26a3, 5da5c22c and e95fb04f
-- write no kind this list leaves out. A rollback to any of them keeps this version recorded, so
-- the earlier daemon's boot announces 20261202111609 still and Dispatch reads it whole at no boot;
-- the guide's way back says how its trees are read again (docs/kubernetes.md, "Rolling back the
-- release that stores no tree").
alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'retention_end', 'state_change', 'state_admission', 'state_boot', 'retro_bound',
  'project_controller_publish', 'close_read', 'close_wait_publish', 'merge_read'));
