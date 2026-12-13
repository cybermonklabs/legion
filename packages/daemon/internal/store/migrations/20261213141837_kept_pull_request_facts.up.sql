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
-- legion_take_pull_request_keys takes the transaction-scoped advisory lock of each pull request
-- number it is given, in ascending order, in the two-key space under namespace 1208005, so a fact
-- that keeps and a path that records one pull request run in series. The repository is not in the
-- key: a configured rename gives one pull request two names, and two pull requests of different
-- repositories with one number only wait for each other.
--
-- Run the way back with every daemon sharing the database stopped. The facts kept then are lost,
-- as a release before this one drops them.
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
