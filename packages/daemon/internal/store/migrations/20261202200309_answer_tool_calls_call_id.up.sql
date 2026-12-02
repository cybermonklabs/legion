-- 20261202200309_answer_tool_calls_call_id.up.sql — the id of the tool call each record is of, and its run.
--
-- Every call of the answer loop's tools is a row of answer_tool_calls, written before the call
-- runs (store.StartAnswerToolCall). call_id is the id of the tool call Oh My Pi handed over, its
-- host_tool_call's toolCallId, which is the id the session writes for that call (its tool-call
-- block's id and its tool result's toolCallId). Oh My Pi keeps a call id unique within one run of
-- an answer alone, and a provider that numbers its calls can give a later run's call an earlier
-- run's id, so run_started names the run that made the call: its start time, in UTC to the
-- microsecond, or the zero time for a question's first run. The restart read pairs a call the
-- session shows with the record of the same tool, id and run, the run its last prompt of the
-- question names. One run holds an id once, so answer_tool_calls_run_call refuses a second record
-- of one question, run and call id. It leaves out call_id '', which no call Oh My Pi hands over
-- has (it mints an id for an empty one): a row recorded before this migration reads '', as do
-- calls recorded without an id.
--
-- No row of answer_tool_calls exists before a daemon wires the answer loop, so neither column
-- needs a default: each is added with one only so the migration stands over a row recorded before
-- it (none outside tests), which reads call_id '', pairing with no call the session shows, and
-- the zero time, the first run's name. Each default is dropped at once, so every later insert
-- names the id and the run.
--
-- There is no down file: migrations here are forward-only. The release before this one names
-- call_id and run_started in no statement and runs no answer loop, so it writes no row of the
-- table, and its migrator refuses no version it does not know (store.Migrate). A rollback leaves
-- the columns, the index and this version's schema_version row as they are, so no statement is
-- owed on the way back and this header carries none: the roll forward finds the version recorded
-- and does not run this file again.
alter table answer_tool_calls add column call_id text not null default '';
alter table answer_tool_calls alter column call_id drop default;
alter table answer_tool_calls add column run_started timestamptz not null default '0001-01-01 00:00:00+00';
alter table answer_tool_calls alter column run_started drop default;
create unique index answer_tool_calls_run_call on answer_tool_calls (question, run_started, call_id) where call_id <> '';
