-- An open pull request's current base no longer identifies its prerequisite after GitHub
-- retargets it. Keep the exact pair until the prerequisite's merge is recorded, so deleting
-- and reusing a branch name cannot give its next pull request the old dependents.
-- A direct notice's marker prevents a second notice for the same move. A retarget copies the
-- prior notice's GitHub merge clock into the pending wait, so a delayed read can distinguish
-- a sibling already open at that merge from a new pull request on a reused branch.
-- The creation clock is GitHub's created_at; existing rows stay unknown until a REST read.
-- A candidate that retargeted itself cannot win by its recorded base alone. Keep when Legion
-- observed that move and the fact that carried it, even before any dependent has a wait.
-- A wait keeps its prerequisite's merge evidence after the issue starts another change and
-- removes the prerequisite's pull request row.
--
-- The way back drops the waits; a release before this one cannot notify a dependent that
-- already retargeted. Already queued notices retain their existing shape. Run the way back
-- with every daemon sharing the database stopped.
--
-- begin;
-- delete from outbox where kind = 'base_merge_clock_read';
-- drop table if exists pull_request_base_merge_waits;
-- alter table pull_requests drop column if exists created_at,
--   drop column if exists base_merge_retargeted_at, drop column if exists base_merge_retarget_fact;
-- delete from schema_version where version = 20261222093044;
-- commit;
alter table pull_requests add column created_at timestamptz,
  add column base_merge_retargeted_at timestamptz,
  add column base_merge_retarget_fact text;

create table pull_request_base_merge_waits (
  base_repo text not null,
  base_number integer not null,
  base_branch text not null,
  base_issue text not null default '',
  base_target text not null default '',
  base_merge_sha text not null default '',
  base_merged_at timestamptz,
  base_created_at timestamptz,
  dependent_repo text not null,
  dependent_number integer not null,
  notified boolean not null default false,
  prior_notice boolean not null default false,
  notice_merged_at timestamptz,
  primary key (base_repo, base_number, dependent_repo, dependent_number),
  foreign key (dependent_repo, dependent_number) references pull_requests (repo, number) on update cascade on delete cascade
);
create index pull_request_base_merge_waits_dependent on pull_request_base_merge_waits (dependent_repo, dependent_number);

-- The wait belongs to the dependent's tree, even after the prerequisite row is deleted.
create trigger pull_request_base_merge_waits_tree_fence
  after insert or update or delete on pull_request_base_merge_waits
  for each row execute function legion_tree_fence('pull_request', 'dependent_repo', 'dependent_number');
create trigger pull_request_base_merge_waits_truncate_fence
  before truncate on pull_request_base_merge_waits
  for each statement execute function legion_tree_fence();
