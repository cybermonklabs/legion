-- Keep the facts of a pull request the daemon does not record yet, and replay them when a path
-- records it (dispatch://INFRA-9065, task U1). A synchronize, a close, a merge, a dequeue, a review or a
-- checks settlement of such a pull request writes one kept_pull_request_facts row, with its stream
-- position: the notification stream's creation time and the message's stream sequence. The path
-- that records the pull request (an opened, a read of a task's pull request, of a task's branches
-- or of a linked pull request) writes the row's recording point, the stream position of its message
-- or the one read just before its read of GitHub (recorded_stream_created and
-- recorded_stream_seq), and replays the kept facts newer than it in stream order; a fact at or
-- before it does nothing (intake's kept.go). A row recorded before this migration keeps no point.
--
-- A kept row also holds the message that delivered its fact as intake_failures holds a message,
-- and nothing more: the consumer, the subject, the time JetStream stored it, its header block and
-- its payload, each byte as it came (bytea), beside the project, the stream sequence and the event
-- source and id the row holds already. A fact kept by a give-up replay holds that give-up's
-- message. So a kept review GitHub reports gone (404 or 410) at its recording is given up whole
-- and replayable: the recorder writes those columns into an intake_failures row given up as
-- 'gone' and deletes the kept row (record's GiveUpGoneKeptReview,
-- 20261214012351_intake_failures_gone.up.sql). No other read answers them.
--
-- legion_take_pull_request_keys takes the transaction-scoped advisory lock of each pull request
-- number it is given, in ascending order, in the two-key space under namespace 1208005, so a fact
-- that keeps and a path that records one pull request run in series. The repository is not in the
-- key: a configured rename gives one pull request two names, and two pull requests of different
-- repositories with one number only wait for each other.
--
-- Run the way back with every daemon sharing the database stopped. The facts kept then are lost,
-- as a release before this one drops them; the drop of the table takes its message columns with it.
--
-- begin;
-- drop function if exists legion_take_pull_request_keys(int[]);
-- alter table pull_requests drop column if exists recorded_stream_created, drop column if exists recorded_stream_seq;
-- drop table if exists kept_pull_request_facts;
-- delete from schema_version where version = 20261213141837;
-- commit;
create table kept_pull_request_facts (
  id bigserial primary key,
  project text not null,
  repo text not null,
  number integer not null,
  kind text not null,
  source text not null,
  event_id text not null,
  stream_created timestamptz not null,
  stream_seq bigint not null,
  fact jsonb not null,
  kept_at timestamptz not null,
  consumer text not null,
  subject bytea not null,
  -- The time JetStream stored the message, truncated to the microseconds PostgreSQL keeps, as
  -- intake_failures.stored_at is.
  stored_at timestamptz not null,
  headers bytea,
  payload bytea not null,
  unique (project, source, event_id)
);

create index kept_pull_request_facts_pull on kept_pull_request_facts (number, lower(repo));
create index kept_pull_request_facts_age on kept_pull_request_facts (project, kept_at);

alter table pull_requests add column recorded_stream_created timestamptz, add column recorded_stream_seq bigint;

create function legion_take_pull_request_keys(p_numbers int[]) returns void language plpgsql as $$
declare
  n int;
begin
  for n in select distinct x from unnest(p_numbers) x where x is not null order by 1 loop
    perform pg_advisory_xact_lock(1208005, n);
  end loop;
end $$;
