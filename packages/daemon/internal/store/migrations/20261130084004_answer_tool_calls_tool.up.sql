-- 20261130084004_answer_tool_calls_tool.up.sql — the answer loop's tool that ran each call
-- (dispatch://INFRA-204).
--
-- The loop's tools are gh, dispatch (Dispatch's own `dispatch` command, run as the stopped agent's
-- session) and web_search, and every call of each is a row of answer_tool_calls, its seq the
-- call's place among all of its answer's calls. tool names the tool that ran it (store.ToolGH,
-- store.ToolDispatch and store.ToolWebSearch), so a reader tells a gh call of unknown outcome,
-- which may have written to GitHub, from a call of another tool. Every row before this one is a gh
-- call, so the column's default is gh, and the check is the one list of the loop's tools. A
-- dispatch or web_search row's app and owner are '', since it runs as no GitHub App.
--
-- There is no down file: migrations here are forward-only. The release before this one names
-- answer_tool_calls in no statement, so it boots with the column standing, and its migrator
-- refuses no version it does not know (store.Migrate). A rollback leaves the column and this
-- version's schema_version row as they are, so no statement is owed on the way back and this
-- header carries none: the roll forward finds the version recorded and does not run this file
-- again.
alter table answer_tool_calls add column tool text not null default 'gh'
  constraint answer_tool_calls_tool_check check (tool in ('gh', 'dispatch', 'web_search'));
