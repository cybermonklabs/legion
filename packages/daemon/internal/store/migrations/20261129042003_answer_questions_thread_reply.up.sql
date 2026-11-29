-- 20261129042003_answer_questions_thread_reply.up.sql — the answer loop's question of a reply in a
-- comment thread (dispatch://INFRA-204).
--
-- A reply in a Dispatch comment thread that mentions nobody is a question for the stopped agent
-- that wrote the newest comment before it, or the thread's root after a person's, and the loop
-- answers it in that thread. Its row's kind is thread_reply, so the check names it beside the four
-- kinds 20261129042002_answer_questions wrote. The check is one list, so this migration names
-- every kind.
--
-- There is no down file: migrations here are forward-only. The release before this one names
-- answer_questions in no statement, so a check on it refuses nothing that release writes, and its
-- migrator refuses no version it does not know (store.Migrate). A rollback leaves the check and
-- this version's schema_version row as they are, so no statement is owed on the way back and this
-- header carries none: the roll forward finds the version recorded and does not run this file
-- again.
alter table answer_questions drop constraint if exists answer_questions_kind_check;
alter table answer_questions add constraint answer_questions_kind_check
  check (kind in ('message', 'mention', 'ask_reply', 'envoy', 'thread_reply'));
