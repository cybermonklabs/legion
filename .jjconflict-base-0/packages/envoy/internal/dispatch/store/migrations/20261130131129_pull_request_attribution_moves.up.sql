-- 20261130131129_pull_request_attribution_moves.up.sql
--
-- The moves of a pull request's issue that wait for their events.
--
--   pull_request_attribution_moves  one row per pull request whose head row took another issue,
--                                   keyed by the name of its repository, as pull_request_heads
--                                   names it, and its number. from_key is the issue the head row
--                                   held before the first move whose events are not appended yet,
--                                   to_key the issue it holds now, and source the source of that
--                                   answer. A second move before the events keeps from_key and
--                                   replaces to_key, source and queued_at, the moment the move
--                                   was queued. A row whose two keys are equal moves nothing.
--
-- No stored row can fail a statement here: the table is new and empty. The statement writes the
-- catalog alone and locks no existing table. The release before this migration names the table
-- nowhere, so it serves beside this one unchanged. Rolling back past this migration is an image
-- rollback alone.
create table pull_request_attribution_moves (
  repo text not null,
  number integer not null,
  from_key text,
  to_key text,
  source text not null,
  queued_at timestamptz not null default clock_timestamp(),
  primary key (repo, number)
);
