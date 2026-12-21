-- The executor records the exact GitHub head it proved was in the merge before it asks GitHub
-- to close that pull request. The close event may arrive after the outbox row has been deleted.
-- Drain the conditional close rows before rollback. The old daemon cannot prove their ancestry.
--
-- begin;
-- do $$ begin
--   if exists (select from outbox where kind = 'task_pull_requests_close' and payload ? 'absorbedBy') then
--     raise exception 'Drain the pending conditional task pull request closes before rolling back.';
--   end if;
-- end $$;
-- drop table if exists task_pull_request_absorptions;
-- delete from schema_version where version = 20261221103436;
-- commit;
create table task_pull_request_absorptions (
  issue text not null references issues (key) on delete cascade,
  generation bigint not null check (generation > 0),
  repo text not null check (repo <> ''),
  number integer not null check (number > 0),
  head_sha text not null check (head_sha <> ''),
  merge_repo text not null check (merge_repo <> ''),
  merge_number integer not null check (merge_number > 0),
  carrier_number integer not null check (carrier_number > 0),
  carrier_sha text not null check (carrier_sha <> ''),
  primary key (issue, generation, repo, number, head_sha)
);
