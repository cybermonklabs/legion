-- A base ancestry answer belongs to the passed head it was read for, and to the base it was read
-- on: the repository, the branch the task's pull request targets (its own pull request's recorded
-- base, else the base the plan gives it) and the commit that branch stood at. The answer counts only
-- while that branch is still the task's base and that head still its passed head.
-- base_ancestry_epoch counts the events that can change an answer read before them (a push or a
-- deletion of the task's base, a retarget, a new base in a plan or a repository correction): a
-- read carries the epoch it began at, and its answer is recorded only at that epoch.
--
-- A roll forward after the way back needs no cleanup of processed events: each base ancestry
-- fact's key names its outbox row, whose id is never reused, so no later read can match an old key.
--
-- Stop the daemons before rolling back. The earlier release does not consume these reads.
--
-- begin;
-- delete from outbox where kind = 'base_ancestry_read';
-- delete from processed_events where source = 'outbox' and event_id like 'base-ancestry:%';
-- alter table plan_tasks drop column if exists passed_head_on_base, drop column if exists passed_head_on_base_repo,
--   drop column if exists passed_head_on_base_branch, drop column if exists passed_head_on_base_tip,
--   drop column if exists base_ancestry_epoch;
-- delete from schema_version where version = 20261219223239;
-- commit;
alter table plan_tasks
  add column passed_head_on_base text not null default '',
  add column passed_head_on_base_repo text not null default '',
  add column passed_head_on_base_branch text not null default '',
  add column passed_head_on_base_tip text not null default '',
  add column base_ancestry_epoch bigint not null default 0;
