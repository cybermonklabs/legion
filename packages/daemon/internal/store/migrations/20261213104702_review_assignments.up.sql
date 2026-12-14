-- 20261213104702_review_assignments.up.sql — the pull request and head an architect assigns the
-- reviewer of an issue (record's ReviewAssignment).
--
-- review_assignments holds one row for each issue: the pull request (repo, number) and its full
-- head that an architect of the issue's tree assigned the issue's reviewer, the issue's generation
-- that architect's authority was read at (generation), the run of the issue's tree read with it
-- (tree_generation, its root's issues.tree_generation), the number of the own pull request of the
-- reviewer the assignment names that the write read beside it (own_pull_request, 0 for none), the
-- claim of that architect (assigned_by) and when (assigned_at). A reviewer's launch reads its
-- commits from this row while its own pull request is not open, the issue stands at that
-- generation, its tree at that run, and the reviewer's own pull request is still that number (the
-- daemon's recordedReviewPR, record's ReviewerPullRequestRow and ReviewAssignmentOf). A new
-- assignment replaces the row (record's PutReviewAssignment), which
-- writes nothing where the issue left that generation or its tree that run, and each clear of a
-- generation that covers the issue deletes it (record's clearReviewAssignments), the clear of a
-- next change among them.
--
-- There is no down file. The way back is the transaction that ends this header, its last
-- paragraph (migrations.WayBack). The release before reads no assignment, so its reviewer of an
-- issue that records no pull request of its own is refused at launch again, as it was. The way
-- back drops the table, which loses each assignment standing, and deletes this migration's
-- schema_version row, so the roll forward applies this file again. Run it with every project's
-- daemon on that database stopped. Each statement runs again with no error.
--
-- begin;
-- drop table if exists review_assignments;
-- delete from schema_version where version = 20261213104702;
-- commit;
create table review_assignments (
  issue text primary key references issues (key) on delete cascade,
  generation bigint not null check (generation >= 0),
  tree_generation bigint not null check (tree_generation >= 0),
  own_pull_request integer not null check (own_pull_request >= 0),
  repo text not null check (btrim(repo) <> ''),
  number integer not null check (number > 0),
  head text not null check (head ~ '^[0-9a-f]{40}$'),
  assigned_by text not null check (btrim(assigned_by) <> ''),
  assigned_at timestamptz not null);
