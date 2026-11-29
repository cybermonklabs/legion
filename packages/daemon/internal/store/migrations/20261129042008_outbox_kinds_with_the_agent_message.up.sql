-- 20261129042008_outbox_kinds_with_the_agent_message.up.sql — the outbox kind agent_message, the
-- answer loop's message to an agent whose claim the daemon released (dispatch://INFRA-204).
--
-- An agent_message row (record.AgentMessage) gives such an agent what the answer loop does not
-- answer for it: the row wakes the claim and delivers the message once the woken session holds its
-- role (20261129042005_released_agent_messages). It runs on the role-message lane, a project's
-- pause holds it, and it holds the issue's pod (the store's idleWaitingKinds), as the other
-- messages to one role do.
--
-- The outbox's kind check is one list, so it is rewritten whole naming every kind: the list of
-- 20261126164240_run_retros.up.sql, its thirty-seven kinds in its order, with agent_message added,
-- thirty-eight in all, which are the kinds of every outbox lane (record.LaneKinds). Its version
-- stands above 20261126164240, and so above the lists of 20261126163320, 20261126110259,
-- 20261122154643, 20261119203047, 20261119003157, 20261117023932 and 20261117000528, which that
-- list stands above too: Migrate applies every unrecorded migration in version order, so a fresh
-- database and an upgrade write this list after each of those, none of which names agent_message.
-- This list must name retro_bound, the three state kinds (state_change, state_admission,
-- state_boot), merge_holds_changed and every other kind of 20261126164240's list, because a
-- database main's release migrated can hold a queued row of each of those kinds when this
-- migration is applied over it, and a list without the kind would fail its ADD CONSTRAINT on that
-- row (SQLSTATE 23514), and Migrate with it (store's
-- TestADatabaseAtMainsNewestMigrationTakesTheAnswerLoopsMigrations).
--
-- There is no down file. This directory keeps none — migrations here are forward-only and no
-- .down.sql file exists — so the way back is the one transaction that closes this header, its last
-- paragraph (migrations.WayBack), run with every daemon of the database stopped and before the
-- release before starts, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1 (docs/kubernetes.md, "Reaching the daemon's database by hand"). The release
-- before needs none of it: it writes and runs no agent_message row, since it puts the kind in no
-- lane and its outbox runs a row only on the lane of its kind (record's UnfinishedLanes leaves out
-- a kind no lane holds), and the check, which keeps every kind of 20261126164240's list, admits
-- every kind that release writes. The way back is owed to the roll forward. A rollback past
-- 20261126164240_run_retros runs that migration's way back, which deletes its version row, so the
-- roll forward applies its list again, and that list names no agent_message: its ADD CONSTRAINT
-- would fail on a queued agent_message row, and, applied after this version, which a rollback
-- without this block leaves recorded, it would leave a check that refuses the kind. With the
-- agent_message rows deleted and this version's row with them, the roll forward applies
-- 20261126164240 and then this file, in version order, so the check ends naming agent_message.
-- This file drops the check where it stands and adds its own, so it runs again over any check it
-- finds. What the way back costs is each queued agent_message row, a message to a released agent
-- that the roll forward does not deliver; the release that adds this migration queues none, since
-- nothing in it starts the answer loop. The outbox holds the rows of every project that shares the
-- database, so every daemon of one database moves back, and forward, together.
--
-- begin;
-- delete from outbox where kind = 'agent_message';
-- delete from schema_version where version = 20261129042008;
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
  'agent_message'));
