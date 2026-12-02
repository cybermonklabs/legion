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
-- thirty-seven kinds, in its order, then this one, and then project_controller_publish,
-- close_read, close_wait_publish and merge_read, forty-two in all. Its version stands above
-- 20261126164240, the list with retro_bound, above 20261126163320, the list with the three state
-- kinds (state_change, state_admission, state_boot), above 20261126110259, the list with
-- merge_holds_changed, and above every other migration below it that writes the list: Migrate
-- applies every unrecorded migration in version order, and a list at a lower version, none of
-- which names queue_timeline_read, would be applied after this one and refuse the kind. The
-- removal of the project merge holds' 20261129041016, the publication of a project's controller's
-- 20261201022639_project_controller_publish, the done-by-checks release's
-- 20261201223437_done_by_checks and the merged-new-work release's 20261201223438_merged_new_work
-- stand above it and write the list again without queue_timeline_read, so
-- 20261202091500_outbox_kinds_with_the_queue_timeline_read_again, above them all, writes it last,
-- with the kind and without merge_holds_changed. 20261126020201_queue_events writes no list: one
-- written again in 20261126020201, without retro_bound, merge_holds_changed and the state kinds,
-- would refuse on the roll forward of that migration's way back every row of those kinds the
-- earlier release queued, and Migrate with it (SQLSTATE 23514).
--
-- It names project_controller_publish (20261201022639), close_read and close_wait_publish
-- (20261201223437) and merge_read (20261201223438), though its version stands below theirs: a
-- store main migrated through 20261201223438 has not recorded this version and can hold pending
-- rows of them when Migrate applies this file over it, as can a store whose rollback of this
-- release ran this file's way back when the roll forward applies it again, and a list without any
-- of them would fail its ADD CONSTRAINT on that row (SQLSTATE 23514), and Migrate with it. On a
-- store migrated afresh, which holds no row, 20261129041016 then writes the list without them, and
-- 20261201022639, 20261201223437 and 20261201223438 add them again in order.
--
-- A daemon of an earlier release refuses no row at the database, since this list admits every
-- kind it writes, and runs no queue_timeline_read row: none of its outbox lanes lists the kind
-- (record.LaneKinds), and its sweep wakes no lane for a kind in no lane
-- (record.Store.UnfinishedLanes).
--
-- There is no down file: migrations here are forward-only. The way back is the one transaction
-- that closes this header, its last paragraph (migrations.WayBack), which the rollback of the
-- release that admits by signals runs second of that release's eight, after the way back of
-- 20261202091500, with every daemon that shares the database stopped (docs/kubernetes.md,
-- "Rolling back the release that admits by signals"). It deletes this version row alone and
-- leaves the list in the check. The delete keeps the roll forward's lists in their order: a
-- rollback that goes on past the release that runs a closed issue's retro after its close runs the
-- way back of 20261126164240 too, whose file the roll forward runs again, and that list names no
-- queue_timeline_read; the roll forward then runs this file after it, and 20261202091500, whose
-- version row step 1 deleted, last, so the check takes every queue_timeline_read row, which every
-- merge-queue fact of the queue signal queues. The queued rows of the kind go with the way back of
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
  'queue_timeline_read', 'project_controller_publish', 'close_read', 'close_wait_publish',
  'merge_read'));
