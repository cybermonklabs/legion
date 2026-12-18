-- 20261129230310_outbox_kinds_with_the_stall_read.up.sql — the outbox admits stall_read, the read
-- of GitHub a stall of an issue's pull request waits on (record.StallRead, dispatch://INFRA-6565 R4):
-- the read of a head's required checks once the check-start deadline after the head was seen has
-- passed.
--
-- The outbox's kind check is one list, so it is rewritten whole naming every kind: the list of
-- 20261129041016_drop_merge_holds.up.sql, its thirty-six kinds in its order, with stall_read added,
-- thirty-seven in all. Its version stands above that list's, and above every earlier list, so on
-- any database this list is the last word: Migrate applies every unrecorded migration in version
-- order, and at a lower version any of those lists, none of which names stall_read, would be
-- applied after this one and refuse the kind. A database the release before migrated can hold a
-- pending row of each of that list's kinds when this migration is applied over it, so this list
-- keeps every one. It leaves out merge_holds_changed, as 20261129041016 does, because no release
-- since that one queues or decodes the kind.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped and before the
-- release before starts, through psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1. The delete of the
-- queued stall reads is owed to the release before, which knows no such kind and whose constraint
-- would refuse each row; each deleted row costs one deadline read of a head until the roll-forward,
-- whose boot arms each open head again, since 20261130032014's way back, run before this one,
-- drops the column that records which heads were armed. An acquisition is a stall read too, and
-- at its bound it queues the architect an ordinary notice of kind pull-request-read-unavailable,
-- which the release before refuses at every attempt as a kind it does not know: its delete is
-- owed too, and each deleted row costs the architect one notice of a pull request no read could
-- find. The rewrite puts back 20261129041016's list. The delete of this migration's row makes the
-- version the store reports that release's own again, and store.apply runs this file again at the
-- roll-forward.
--
-- begin;
-- delete from outbox where kind = 'stall_read';
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'pull-request-read-unavailable';
-- alter table outbox drop constraint if exists outbox_kind_check;
-- alter table outbox add constraint outbox_kind_check check (kind in (
--   'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
--   'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
--   'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
--   'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
--   'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
--   'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
--   'state_change', 'state_admission', 'state_boot', 'retro_bound'));
-- delete from schema_version where version = 20261129230310;
-- commit;
alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'state_change', 'state_admission', 'state_boot', 'retro_bound', 'stall_read'));
