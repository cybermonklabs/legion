-- 20261202073005_released_agent_messages.up.sql — the answer loop's mark of a question for an
-- agent whose claim the daemon released.
--
-- The answer loop answers for an agent whose claim the daemon released (suspended_by = 'released':
-- an idle release of its issue pod, or a project's pause) as it answers for any stopped agent, and
-- gives that agent everything else it does not answer through one outbox row, which is for waking
-- the claim and delivering the message once the woken session holds its role: the outbox kind
-- agent_message (record.AgentMessage), which 20261203093000_outbox_kind_agent_message inserts
-- into the outbox's table of kinds, outbox_kinds.
--
-- answer_questions.wake marks a question whose claim was released when the loop received or
-- decided it: a person's decision that also asks, received for a released claim, is held for the
-- row the loop writes once the question is posted, and a reply the loop does not post for a
-- released claim is given to the agent through that row in its place. Every row before this one
-- was received and decided without it, so the column's default is false. Such a question ends
-- woken (store.QuestionWoken), a state the state check names beside the seven
-- 20261202073002_answer_questions wrote; the check is one list, so this migration names every
-- state.
--
-- There is no down file: migrations here are forward-only. The release before this one names
-- answer_questions in no statement, so it boots with the column and the state check standing, and
-- its migrator refuses no version it does not know (store.Migrate). A rollback leaves the column,
-- the state check and this version's schema_version row as they are, so no statement is owed on
-- the way back and this header carries none: the roll forward finds the version recorded and does
-- not run this file again.
alter table answer_questions add column wake boolean not null default false;
alter table answer_questions drop constraint if exists answer_questions_state_check;
alter table answer_questions add constraint answer_questions_state_check
  check (state in ('received', 'generating', 'appended', 'posted', 'forwarded', 'passed_on', 'dropped', 'woken'));
