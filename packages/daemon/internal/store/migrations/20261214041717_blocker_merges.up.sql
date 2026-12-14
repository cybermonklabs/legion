-- 20261214041717_blocker_merges.up.sql — the daemon keeps what it read of each blocker's merge, and
-- which started issues accepted that merge.
--
-- An issue Dispatch lists as blocked by another can start once that blocker is done or has merged
-- its work. Admission judges that inside a transaction that performs no I/O, so the controller tick
-- reads each blocker's pull requests from Dispatch and GitHub before its fact and writes the read
-- here (record.Store.PutBlockerMerge), and the judgement reads it with the Dispatch mirror
-- (record.Store.DispatchIssuesOf).
--
-- blocker_merges holds one row for each blocker the tick read: issue its key, read_at when the
-- tick read it (a read older than the row changes nothing), known whether Dispatch's read named
-- the issue's pull request and links, pull_requests each pull request recorded on the issue with
-- its state, base, its repository's default branch and its merge time (record.BlockerPullRequest),
-- history_known whether the issue's event log was read, and reopened_at the last time that log
-- moved the issue from done to another status, null for never.
--
-- blocker_acceptances holds one row for each blocker whose merge a started issue accepted:
-- dependent the started issue, blocker the issue it waits on, generation the dependent's
-- generation when it accepted. A later pull request or reopen of the blocker takes no slot from
-- that generation of the dependent (record.Store.AcceptBlockers).
--
-- The migration adds two tables and changes none an earlier release reads. The release before
-- names neither table in any statement, so the way back below drops both and deletes this
-- migration's version row. A release without these tables holds every blocked issue until its
-- blockers are done, and the roll forward creates both tables again, empty: the next controller
-- tick reads every blocker's merge again, and a started issue whose acceptance the drop lost gives
-- its slot back only if its blocker has since opened a pull request or been reopened.
--
-- The way back below is one transaction, and each of its statements runs again with no error.
-- Run it with every daemon of the database stopped, in a rollback to a release that does not hold
-- this migration, in its place among the ways back of the rollback ("The ways back a rollback
-- runs" in docs/kubernetes.md).
--
-- begin;
-- drop table if exists blocker_merges;
-- drop table if exists blocker_acceptances;
-- delete from schema_version where version = 20261214041717;
-- commit;
create table blocker_merges (
  issue text primary key,
  read_at timestamptz not null,
  known boolean not null,
  pull_requests jsonb not null check (jsonb_typeof(pull_requests) = 'array'),
  history_known boolean not null,
  reopened_at timestamptz
);
create table blocker_acceptances (
  dependent text not null,
  blocker text not null,
  generation bigint not null check (generation >= 0),
  primary key (dependent, blocker)
);
