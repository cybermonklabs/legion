-- An open pull request's current base no longer identifies its prerequisite after GitHub
-- retargets it. Keep the exact pair until the prerequisite's merge is recorded, so deleting
-- and reusing a branch name cannot give its next pull request the old dependents.
-- The merge's base, not a potentially stale observation of the prerequisite, identifies
-- which retargets GitHub could have made for this merge.
--
-- The way back drops the waits; a release before this one cannot notify a dependent that
-- already retargeted. Already queued notices retain their existing shape. Run the way back
-- with every daemon sharing the database stopped.
--
-- begin;
-- drop table if exists pull_request_base_merge_waits;
-- delete from schema_version where version = 20261222093044;
-- commit;
create table pull_request_base_merge_waits (
  base_repo text not null,
  base_number integer not null,
  dependent_repo text not null,
  dependent_number integer not null,
  retargeted_base text not null,
  primary key (base_repo, base_number, dependent_repo, dependent_number, retargeted_base),
  foreign key (base_repo, base_number) references pull_requests (repo, number) on update cascade on delete cascade,
  foreign key (dependent_repo, dependent_number) references pull_requests (repo, number) on update cascade on delete cascade
);
create index pull_request_base_merge_waits_dependent on pull_request_base_merge_waits (dependent_repo, dependent_number);
