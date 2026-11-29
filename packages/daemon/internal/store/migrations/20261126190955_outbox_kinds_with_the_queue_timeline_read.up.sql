-- 20261126190955_outbox_kinds_with_the_queue_timeline_read.up.sql — the outbox kind that reads a
-- pull request's merge-queue timeline for the queue signal of admission by signals
-- (queue_timeline_read).
--
-- A queue_timeline_read row reads one pull request's timeline from GitHub outside the fact lock,
-- after GitHub reported the pull request enqueued, dequeued or merged, and applies what it read as
-- intake.QueueTimeline, whose events admission keeps in queue_events (20261126020201). It rides
-- the signals lane (internal/record's lanes).
--
-- The check is one list, so this migration names every kind, as 20261126164240 did: its
-- thirty-seven kinds, in its order, and then this one, thirty-eight in all. Its version stands
-- above 20261126164240, the list with retro_bound, above 20261126163320, the list with the three
-- state kinds (state_change, state_admission, state_boot), above 20261126110259, the list with
-- merge_holds_changed, and above every other migration that writes the list, so on any database
-- this list is the last word: Migrate applies every unrecorded migration in version order, and a
-- list at a lower version, none of which names queue_timeline_read, would be applied after this
-- one and refuse the kind. No other migration of its release writes the list: one written again
-- in 20261126020201, without retro_bound, merge_holds_changed and the state kinds, would refuse
-- on the roll forward of that migration's way back every row of those kinds the earlier release
-- queued, and Migrate with it (SQLSTATE 23514). A rollback of the release runs this migration's
-- way back with the release's other six, newest first, and this one is the newest, so its roll
-- forward runs this file again, after every lower list that roll forward runs (the paragraph
-- above the way back, below).
--
-- Earlier builds of this branch wrote this list with fewer kinds, and another in 20261126020201;
-- a database one of them migrated is a test's own, to make again.
--
-- A daemon of an earlier release refuses no row at the database, since this list admits every
-- kind it writes, and runs no queue_timeline_read row: none of its outbox lanes lists the kind
-- (record.LaneKinds), and its sweep wakes no lane for a kind in no lane
-- (record.Store.UnfinishedLanes).
--
-- There is no down file: migrations here are forward-only. The way back is the one transaction
-- that closes this header, its last paragraph (migrations.WayBack), which the rollback of the
-- release that admits by signals runs first of that release's seven, with every daemon that
-- shares the database stopped (docs/kubernetes.md, "Rolling back the release that admits by
-- signals"). It deletes this version row alone and leaves this list in the check, which admits
-- every kind an earlier release writes. The delete is owed to the roll forward: a rollback that
-- goes on past the release that runs a closed issue's retro after its close runs the way back of
-- 20261126164240 too, whose file the roll forward runs again, and that list names no
-- queue_timeline_read; with this version still recorded, Migrate would skip this file and leave
-- that list behind, which refuses every queue_timeline_read row and so rolls back every
-- merge-queue fact that queues one. The queued rows of the kind go with the way back of
-- 20261126020201, which deletes them.
--
-- begin;
-- delete from schema_version where version = 20261126190955;
-- commit;
alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'merge_holds_changed', 'state_change', 'state_admission', 'state_boot', 'retro_bound',
  'queue_timeline_read'));
