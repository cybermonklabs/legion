-- 20261129050100_outbox_kinds_with_the_wait_due.up.sql — the outbox kind that brings a phase
-- worker's wait to its time (wait_due, dispatch://INFRA-2040 R3, D5 of its plan).
--
-- A worker's declaration of a wait queues one row due at the wait's time, in the transaction that
-- records the wait (record.WaitDue, workflow's waitDeclared), as a production check's next look is
-- a check_wake row. The lifecycle lane runs it when it comes due, under every runtime, and its
-- handler ends the wait and writes the wait's own task, or ends nothing for a wait that is already
-- over (workflow's waitDue).
--
-- The check is one list, so the migration that sets it names every kind. This one follows the list
-- of 20261126164240_run_retros: that migration's thirty-seven kinds, in its order — step_record,
-- plan_record, conflict_confirm, merge_forward, design_changes, pending_basis_seed, reparent_seed,
-- merge_holds_changed, state_change, state_admission, state_boot, phase_ended and retro_bound among
-- them — and this one, thirty-eight in all. Its version stands above every migration of main, its
-- newest 20261127193428_claim_left among them, and above 20261126164240 on purpose: Migrate
-- applies every unrecorded migration in version order, so the list with the higher version is the
-- last word on any database. A version below 20261126164240 would let that migration run after
-- this one on a fresh database and write its list without wait_due, which would refuse every
-- wait_due row, and a list that left out any of 20261126164240's kinds would refuse every row of
-- it and fail the upgrade of a database that holds one pending. It drops the constraint if it
-- exists before adding it, so it is safe on a database at either release.
--
-- Earlier builds of this branch numbered this migration below main's 20261127193428, until the
-- forward merge of 2026-11-29 brought in that migration and main's 20261126164240, whose list
-- leaves wait_due out. No deployment ran the older version. A database a build of this branch
-- migrated before this merge records the older version, and it is a test's own, to make again.
--
-- A rollback to a release before this one and not before 20261126164240_run_retros needs nothing
-- of these rows: that release puts the kind in no outbox lane (record's laneKinds), so it never
-- decodes or runs a wait_due row, and the row holds back no other row. The name stays in the
-- check, which refuses nothing an earlier release writes. The roll forward runs each row that came
-- due meanwhile at once.
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped, through psql
-- '<postgres_dsn>' -X -v ON_ERROR_STOP=1, at a rollback to a release before
-- 20261126164240_run_retros, before that migration's own way back runs (every way back runs newest
-- first). That way back deletes run_retros's version row, so the roll-forward runs run_retros
-- again, and its list, which has no wait_due, becomes the check: its ADD CONSTRAINT validates the
-- rows the outbox holds, and a wait_due row fails it (SQLSTATE 23514), and Migrate with it. So the
-- block deletes every wait_due row, and deletes this version's row, so the roll-forward runs this
-- file again after run_retros and its list, with wait_due, is the last word again. A wait whose
-- time row is gone would stand with no time to end it and keep its worker unreminded, so the block
-- ends every wait that stands, with the cause `way back`, ended by
-- `store/migrations:20261129050100`; no reader of claim_waits.end_cause holds it to a list. What it
-- costs is each wait that stood at the rollback: after the roll-forward its worker is judged as one
-- that declared none, and declares a new wait if it still waits. The outbox and claim_waits hold
-- the rows of every project that shares the database, so every daemon of one database moves back,
-- and forward, together. The way back of 20261129050000_claim_waits, which every rollback past this
-- change runs, comes after this one.
--
-- begin;
-- update claim_waits set ended_at = now(), end_cause = 'way back', ended_by = 'store/migrations:20261129050100' where ended_at is null;
-- delete from outbox where kind = 'wait_due';
-- delete from schema_version where version = 20261129050100;
-- commit;
alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'issue_branch', 'issue_suspend', 'check_wake',
  'check_look', 'check_bound', 'role_message', 'phase_ended', 'issue_bundle', 'issue_release',
  'gated_steps_publish', 'claim_release', 'hook_prompt', 'design_gates_publish', 'update_ask',
  'merge_queue_read', 'merge_queue_removal', 'role_holders_publish', 'step_record', 'plan_record',
  'conflict_confirm', 'merge_forward', 'design_changes', 'pending_basis_seed', 'reparent_seed',
  'merge_holds_changed', 'state_change', 'state_admission', 'state_boot', 'retro_bound', 'wait_due'));
