-- 20261202091500_outbox_kinds_with_the_queue_timeline_read_again.up.sql — the outbox kind that
-- reads a pull request's merge-queue timeline for the queue signal of admission by signals
-- (queue_timeline_read), in the kind check that 20261201223438_merged_new_work writes.
--
-- 20261126190955_outbox_kinds_with_the_queue_timeline_read adds queue_timeline_read to the
-- outbox's kind check, and 20261129041016_drop_merge_holds,
-- 20261201022639_project_controller_publish, 20261201223437_done_by_checks and
-- 20261201223438_merged_new_work, whose versions stand above it, each write the check again whole
-- without it. Migrate applies every unrecorded migration in version order, so on a database
-- migrated through any of those four the check refuses every queue_timeline_read row, and with it
-- every merge-queue fact of the queue signal, which queues one in the fact's own transaction.
--
-- The check is one list, so this migration names every kind: the list of 20261201223438, its forty
-- kinds in its order, and then queue_timeline_read, forty-one in all. Its version stands above
-- every other migration that writes the list, 20261201223438, 20261201223437, 20261201022639,
-- 20261129041016 and 20261126190955 among them, so on any database this list is the last word. It
-- names every kind of the list of 20261201223438, project_controller_publish, close_read,
-- close_wait_publish and merge_read among them, of each of which a database can hold a pending row
-- when this migration is applied over it, and a list without the kind would fail its ADD
-- CONSTRAINT on that row (SQLSTATE 23514), and Migrate with it. It names no merge_holds_changed,
-- which 20261129041016 deletes and no daemon of this release queues.
--
-- A daemon of an earlier release refuses no row at the database, since this list admits every
-- kind it writes, and runs no queue_timeline_read row: none of its outbox lanes lists the kind
-- (record.LaneKinds).
--
-- There is no down file: migrations here are forward-only. The way back is the one transaction
-- that closes this header, its last paragraph (migrations.WayBack), which the rollback of the
-- release that admits by signals runs first of that release's eight, with every daemon that
-- shares the database stopped (docs/kubernetes.md, "Rolling back the release that admits by
-- signals"). It deletes this version row alone and leaves this list in the check, which names
-- every kind the earlier release writes. The delete is owed to the roll forward. A rollback that
-- goes on past the release of 20261201223438, 20261201223437 or 20261129041016 runs that release's
-- way back too, and the roll forward runs that file again, whose list names no
-- queue_timeline_read; with this version still recorded, Migrate would skip this file and leave
-- that list behind, which refuses every queue_timeline_read row and so rolls back every
-- merge-queue fact that queues one. Where the rollback runs the way back of 20261126190955 too,
-- the roll forward runs that file again, whose list names merge_holds_changed, and this file again
-- after it, so the check is this list, as on a database migrated afresh. The queued rows of the
-- kind go with the way back of 20261126020201, which deletes them.
--
-- begin;
-- delete from schema_version where version = 20261202091500;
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
  'close_read', 'close_wait_publish', 'merge_read', 'queue_timeline_read'));
