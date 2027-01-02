-- The pull requests whose head row a result's commit read made, with no GitHub event of the
-- pull request since. A launch or a report takes no pull request's identity from such a row
-- (workflowstore.ReadReportPullIdentityInRepository and its neighbours): it waits for the event.
-- The commit read that makes the row inserts its key here, and a write of the row from an event,
-- or from a native import's read of the pull request, deletes it.
--
--   repo    the row's repository, lower-case, as pull_request_heads' unique key compares it.
--   number  the row's number.
--
-- A stored row is in no commit read's mark, so this migration fills nothing. During the roll the
-- release before neither writes nor reads this table: a row its commit read makes gives its
-- identity at once, as before, and a row this release marked waits for an event this release
-- writes.
create table if not exists pull_request_commit_read_heads (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    primary key (repo, number)
);

grant select (repo, number) on pull_request_commit_read_heads to dispatch_reader;
