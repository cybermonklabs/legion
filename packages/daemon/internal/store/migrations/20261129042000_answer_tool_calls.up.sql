-- 20261129042000_answer_tool_calls.up.sql — every gh call the daemon's answer loop runs for a
-- stopped agent (dispatch://INFRA-204).
--
-- A row is written before the call runs and finished after (store.StartAnswerToolCall and
-- store.FinishAnswerToolCall): result is what the model read (gh's output, cut to the answer's
-- bound, or the refusal), exit gh's exit status (null when gh never started), finished_at when it
-- ended. A row with no result is a call whose outcome is unknown, one the daemon stopped during. A
-- call is keyed by the question it answered and its place among that answer's calls, seq, so a
-- call is recorded once and never made again under the same number. args are the gh arguments as
-- run, app the App role whose token ran it, owner the repository owner whose gh directory it ran
-- with.
--
-- There is no down file: migrations here are forward-only. The release before this one names
-- answer_tool_calls in no statement, and its migrator applies each migration it embeds that the
-- database has not recorded and refuses no version it does not know (store.Migrate), so it boots
-- with the table standing. A rollback leaves the table and this version's schema_version row as
-- they are, so no statement is owed on the way back and this header carries none: the roll forward
-- finds the version recorded, does not run this file again, and finds every call as this release
-- left it.
create table answer_tool_calls (
  question text not null,
  seq integer not null check (seq > 0),
  args jsonb not null,
  app text not null,
  owner text not null,
  started_at timestamptz not null,
  result text,
  exit integer,
  finished_at timestamptz,
  primary key (question, seq)
);
