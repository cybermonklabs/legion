-- 20261214041717_blocker_merges.up.sql — the daemon keeps what it knows of each blocker's merge,
-- and which started issues accepted a merge.
--
-- An issue Dispatch lists as blocked by another can start once that blocker is done or has merged
-- its work. Admission judges this inside a transaction that performs no I/O, so every fact the
-- judgement needs is written here before it (record.Store.DispatchIssuesOf reads them).
--
-- blocker_merges holds one row for each blocker some mirrored issue waits on whose pull requests
-- the controller tick read: for a blocker the daemon does not record, every pull request Dispatch
-- and the issue's links name; for one it records, those the record holds no row of. issue is its
-- key, read_at when the tick read it (a read older than the row changes nothing),
-- known whether Dispatch's read named the issue's pull request and links, pull_requests each pull
-- request recorded on the issue with its state, head branch and the repository that branch lives
-- in, base, its repository's default branch and its merge time (record.BlockerPullRequest),
-- history_known whether the issue's event log was
-- read, reopened_at the last time that log moved the issue from done to another status, null for
-- never, seq the Dispatch sequence of the read of the issue the pull requests came from, 0 where
-- Dispatch answered none, status the issue's status at that read, and planned each planned merge
-- of the issue's plan as Dispatch serves it, with the repository Dispatch resolves the issue to and
-- the branch of the task (record.PlannedMerge), null where that read served no plan.
--
-- blocker_tracks holds, for each issue some mirrored issue lists as a blocker, what decides a
-- recorded blocker's merge beside its pull_requests and pull_request_links rows, from the Dispatch
-- events and reads the mirror applied (record.BlockerTrack): status the issue's status at
-- status_seq, history_known whether reopened_at, the time of the Dispatch event of its last move
-- from done (null for none), is known, and attributed each pull request Dispatch attributes to it,
-- as of attribution_seq, null where that is not known. Unknown holds the wait, and so does a
-- mirror row of the issue past status_seq, whose move no event has timed.
--
-- blocker_acceptances holds one row for each blocker whose merge a started issue accepted:
-- dependent the started issue, blocker the issue it waits on, generation the dependent's
-- generation when it accepted. A later pull request or reopen of the blocker takes no slot from
-- that generation of the dependent (record.Store.AcceptBlockers).
--
-- blocker_cuts holds the first cut_seq at which a dependent's generation stood past a done blocker
-- with no read proving its merge: evidence a later read decides (record.Store.ResolveBlockerCut).
--
-- repository_default_branches holds the default branch of each repository a linked pull request
-- merges into, as the read of the link found it (record.Store.PutRepositoryDefaultBranch), keyed by
-- the repository in lower case.
--
-- The earlier release reads none of these tables. The way back drops them and the version row.
-- Rolling forward again starts with no merge observations or acceptances; a later tick must read
-- blocker facts again.
--
-- The way back below is one transaction, and each of its statements runs again with no error.
-- Run it with every daemon of the database stopped, in a rollback to a release that does not hold
-- this migration, in its place among the ways back of the rollback ("The ways back a rollback
-- runs" in docs/kubernetes.md).
--
-- begin;
-- drop table if exists blocker_merges;
-- drop table if exists blocker_tracks;
-- drop table if exists blocker_acceptances;
-- drop table if exists blocker_cuts;
-- drop table if exists repository_default_branches;
-- drop index if exists dispatch_issues_blockers_gin;
-- delete from schema_version where version = 20261214041717;
-- commit;
create index dispatch_issues_blockers_gin on dispatch_issues using gin (blockers);
create table blocker_merges (
  issue text primary key,
  read_at timestamptz not null,
  known boolean not null,
  pull_requests jsonb not null check (jsonb_typeof(pull_requests) = 'array'),
  history_known boolean not null,
  reopened_at timestamptz,
  seq bigint not null default 0,
  status text not null default '',
  planned jsonb check (planned is null or jsonb_typeof(planned) = 'array')
);
create table blocker_tracks (
  issue text primary key,
  status text not null,
  status_seq bigint not null,
  history_known boolean not null,
  reopened_at timestamptz,
  attributed jsonb check (attributed is null or jsonb_typeof(attributed) = 'array'),
  attribution_seq bigint not null default 0
);
create table blocker_acceptances (
  dependent text not null,
  blocker text not null,
  generation bigint not null check (generation >= 0),
  primary key (dependent, blocker)
);
create table blocker_cuts (
  dependent text not null,
  blocker text not null,
  generation bigint not null check (generation >= 0),
  cut_seq bigint not null check (cut_seq > 0),
  primary key (dependent, blocker, generation)
);
create index blocker_cuts_blocker on blocker_cuts (blocker);
create table repository_default_branches (
  repo text primary key check (repo = lower(repo)),
  default_branch text not null check (default_branch <> '')
);
