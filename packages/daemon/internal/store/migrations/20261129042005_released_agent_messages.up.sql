-- 20261129042005_released_agent_messages.up.sql — the answer loop's messages for an agent whose
-- claim the daemon released (dispatch://INFRA-204).
--
-- The answer loop answers for an agent whose claim the daemon released (suspended_by = 'released':
-- an idle release of its issue pod, or a project's pause) as it answers for any stopped agent, and
-- gives that agent everything else it does not answer through one outbox row that wakes the claim
-- and delivers the message once the woken session holds its role. That row is the outbox kind
-- agent_message (record.AgentMessage). It runs on the role-message lane, a project's pause holds
-- it, and it holds the issue's pod (the store's idleWaitingKinds), as the other messages to one
-- role do.
--
-- The outbox's kind check is one list, so it is rewritten whole naming every kind: the list of
-- 20261126164240_run_retros.up.sql, its thirty-seven kinds in its order, with agent_message added,
-- thirty-eight in all, which are the kinds of every outbox lane (record.LaneKinds). Its version
-- stands above 20261126164240, and so above the lists of 20261126163320, 20261126110259,
-- 20261122154643, 20261119203047, 20261119003157, 20261117023932 and 20261117000528, which that
-- list stands above too, so on any database this list is the last word: Migrate applies every
-- unrecorded migration in version order, and at a lower version any of those lists, none of which
-- names agent_message, would be applied after this one and refuse the kind. This list must name
-- retro_bound, the three state kinds (state_change, state_admission, state_boot),
-- merge_holds_changed and every other kind of 20261126164240's list, because a database main's
-- release migrated can hold a queued row of each of those kinds when this migration is applied
-- over it, and a list without the kind would fail its ADD CONSTRAINT on that row (SQLSTATE 23514),
-- and Migrate with it (store's TestADatabaseAtMainsNewestMigrationTakesTheAnswerLoopsMigrations).
--
-- answer_questions.wake marks a question whose claim was released when the loop received or
-- decided it: a person's decision that also asks, received for a released claim, is held for the
-- row the loop writes once the question is posted, and a reply the loop does not post for a
-- released claim is given to the agent through that row in its place. Every row before this one
-- was received and decided without it, so the column's default is false. Such a question ends
-- woken (store.QuestionWoken), a state the state check names beside the seven
-- 20261129042002_answer_questions wrote; the check is one list, so this migration names every
-- state.
--
-- There is no down file: migrations here are forward-only. The release before this one names
-- answer_questions in no statement, so it boots with the column and the state check standing, and
-- its migrator refuses no version it does not know (store.Migrate). The kind check admits every
-- kind that release writes, since it names every kind of 20261126164240's list. That release knows
-- no agent_message kind and puts it in no lane, and its outbox runs a row only on the lane of its
-- kind (record's UnfinishedLanes leaves out a kind no lane holds), so it never decodes or runs an
-- agent_message row this release left queued, and such a row holds back no other row; nor does it
-- hold an issue's pod there, since that release's idleWaitingKinds do not name it. The row waits
-- through the rollback and runs at the roll forward. What the rollback costs is the time: the
-- released agent the row is for is not woken for that message while the release before runs. A
-- rollback leaves the column, both checks and this version's schema_version row as they are, so
-- no statement is owed on the way back and this header carries none: the roll forward finds the
-- version recorded and does not run this file again.
alter table answer_questions add column wake boolean not null default false;
alter table answer_questions drop constraint if exists answer_questions_state_check;
alter table answer_questions add constraint answer_questions_state_check
  check (state in ('received', 'generating', 'appended', 'posted', 'forwarded', 'passed_on', 'dropped', 'woken'));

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
