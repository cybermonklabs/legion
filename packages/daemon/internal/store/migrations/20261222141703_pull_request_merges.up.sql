-- A generation clear deletes pull request rows, not the merges GitHub made. Keep the observed
-- merges for the forward ancestry check and the reverse wake walk. taken_in records the issue's
-- own take, not a linked merge or the merge of a different task. A later take to the final base
-- supersedes an earlier stacked take even after its pull request row is cleared.
--
-- The backfill uses recorded merged rows only. Mark an own take only where the recorded own
-- merge is also the snapshot of an issue already in verifying or done.
--
-- To roll back with every daemon stopped:
--
-- begin;
-- drop table if exists pull_request_merges;
-- create index if not exists pull_requests_stacked_on_base on pull_requests (lower(repo), base)
--   where state = 'merged' and merged_into_issue_base;
-- delete from schema_version where version = 20261222141703;
-- commit;
create table pull_request_merges (
  repo text not null,
  number integer not null check (number > 0),
  issue text not null references issues(key) on delete cascade,
  branch text not null,
  base text not null,
  head_sha text not null,
  merge_sha text not null,
  merged_at timestamptz,
  merged_into_issue_base boolean not null,
  taken_in bigint
);

create unique index pull_request_merges_identity on pull_request_merges (lower(repo), number);
create index pull_request_merges_from_branch on pull_request_merges (lower(repo), branch);
create index pull_request_merges_into_branch on pull_request_merges (lower(repo), base) where merged_into_issue_base;
create index pull_request_merges_taken on pull_request_merges (issue, taken_in desc, merged_at desc nulls last, number desc, repo)
  where taken_in is not null;

insert into pull_request_merges (repo, number, issue, branch, base, head_sha, merge_sha, merged_at, merged_into_issue_base, taken_in)
select p.repo, p.number, p.issue, p.branch, p.base, p.head_sha, p.merge_sha, p.merged_at, p.merged_into_issue_base,
  case when p.merged_as_own and i.phase in ('verifying', 'done') and i.merge_number = p.number and lower(i.merge_repo) = lower(p.repo)
    then i.generation end
from pull_requests p join issues i on i.key = p.issue
where p.state = 'merged';

drop index pull_requests_stacked_on_base;
