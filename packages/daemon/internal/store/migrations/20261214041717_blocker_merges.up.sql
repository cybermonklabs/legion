-- 20261214041717_blocker_merges.up.sql — the daemon keeps what it read of each blocker it does not
-- record, when each mirrored issue last left done, and which started issues accepted a merge.
--
-- An issue Dispatch lists as blocked by another can start once that blocker is done or has merged
-- its work. Admission judges that inside a transaction that performs no I/O, so the controller tick
-- reads each blocker's pull requests from Dispatch and GitHub before its fact and writes the read
-- here (record.Store.PutBlockerMerge), and the judgement reads it with the Dispatch mirror
-- (record.Store.DispatchIssuesOf).
--
-- A blocker the daemon records is judged from its pull_requests rows, which GitHub's events keep,
-- and from dispatch_issues.reopened_at, the moment the mirror last applied a reading that moved the
-- issue out of done (record.Store.PutDispatchIssue); a merge before it counts for nothing.
-- blocker_merges holds one row for each other blocker the tick read: issue its key, read_at when
-- the tick read it (a read older than the row changes nothing), known whether Dispatch's read named
-- the issue's pull request and links, pull_requests each pull request recorded on the issue with
-- its state, base, its repository's default branch and its merge time (record.BlockerPullRequest),
-- history_known whether the issue's event log was read, reopened_at the last time that log
-- moved the issue from done to another status, null for never, and seq the Dispatch sequence of the
-- read of the issue the pull requests came from, 0 where Dispatch answered none.
-- blocker_acceptances holds one row for each blocker whose merge a started issue accepted:
-- dependent the started issue, blocker the issue it waits on, generation the dependent's
-- generation when it accepted. A later pull request or reopen of the blocker takes no slot from
-- that generation of the dependent (record.Store.AcceptBlockers).
--
-- The migration adds two tables and a nullable column, and changes nothing an earlier release
-- reads. The release before names none of them, so the way back below drops them and deletes this
-- migration's version row. A release without them holds every blocked issue until its blockers are
-- done, and the roll forward creates them again, empty: the next controller tick reads every
-- unrecorded blocker's merge again, a reopen before the roll forward is no longer known, and a
-- started issue whose acceptance the drop lost gives its slot back only if its blocker has since
-- opened a pull request or been reopened.
--
-- The way back below is one transaction, and each of its statements runs again with no error.
-- Run it with every daemon of the database stopped, in a rollback to a release that does not hold
-- this migration, in its place among the ways back of the rollback ("The ways back a rollback
-- runs" in docs/kubernetes.md).
--
-- begin;
-- drop table if exists blocker_merges;
-- drop table if exists blocker_acceptances;
-- drop table if exists repository_default_branches;
-- alter table dispatch_issues drop column if exists reopened_at;
-- delete from schema_version where version = 20261214041717;
-- commit;
create table blocker_merges (
  issue text primary key,
  read_at timestamptz not null,
  known boolean not null,
  pull_requests jsonb not null check (jsonb_typeof(pull_requests) = 'array'),
  history_known boolean not null,
  reopened_at timestamptz,
  seq bigint not null default 0
);
create table blocker_acceptances (
  dependent text not null,
  blocker text not null,
  generation bigint not null check (generation >= 0),
  primary key (dependent, blocker)
);
alter table dispatch_issues add column reopened_at timestamptz;
-- The default branch of each repository a linked pull request merges into, as the read of the link
-- found it (record.Store.PutRepositoryDefaultBranch), keyed by the repository in lower case.
create table repository_default_branches (
  repo text primary key check (repo = lower(repo)),
  default_branch text not null check (default_branch <> '')
);
