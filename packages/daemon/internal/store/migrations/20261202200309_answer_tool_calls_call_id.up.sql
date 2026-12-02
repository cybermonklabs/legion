-- 20261202200309_answer_tool_calls_call_id.up.sql — the id of the tool call each record is of.
--
-- Every call of the answer loop's tools is a row of answer_tool_calls, written before the call
-- runs (store.StartAnswerToolCall). call_id is the id of the tool call Oh My Pi handed over, its
-- host_tool_call's toolCallId, which is the id the session writes for that call (its tool-call
-- block's id and its tool result's toolCallId), so the restart read pairs a call the session
-- shows with the record of the same id. No row of answer_tool_calls exists before a daemon wires
-- the answer loop, so the column needs no default: it is added with '' only so the migration
-- stands over a row recorded before it (none outside tests), which reads '' and pairs with no
-- call the session shows, since every call Oh My Pi hands over has an id. The default is dropped
-- at once, so every later insert names the id.
--
-- There is no down file: migrations here are forward-only. The release before this one names
-- call_id in no statement and runs no answer loop, so it writes no row of the table, and its
-- migrator refuses no version it does not know (store.Migrate). A rollback leaves the column and
-- this version's schema_version row as they are, so no statement is owed on the way back and this
-- header carries none: the roll forward finds the version recorded and does not run this file
-- again.
alter table answer_tool_calls add column call_id text not null default '';
alter table answer_tool_calls alter column call_id drop default;
