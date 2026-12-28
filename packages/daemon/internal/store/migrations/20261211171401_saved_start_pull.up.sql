-- 20261211171401_saved_start_pull.up.sql — the pull request selected for saved start text.
--
-- A start that keeps composed work for later keeps its pull-request selection beside the text:
-- issues.children_wait_pull_* for children_wait_task, plan_tasks.start_pull_* for start_task,
-- and step_starts.given_pull_* for given_task. Each has three states: known with repository and
-- positive number selects that row; known with empty repository and zero number selects none;
-- false with empty repository and zero number is unknown. Every existing row stays unknown.
-- The daemon sends unknown saved work as the preceding release did, without inferring an identity
-- from its text. A known selection supplies the new run's start commit and recorded identity.
-- It does not change the identity updates of open runs or the historical identity of ended runs.
-- plan_tasks.start_first separately marks a newly deferred first start, whose text names no own
-- pull request. Its actual start resolves the task's pull request before composing given_task and
-- saves that one selection, or a known absence, in step_starts.given_pull_*. Its false default
-- leaves legacy work unmarked, even when its origin is admitted. Join and agent waits and carried
-- runs preserve the mark; a move or stop clears it.
--
-- Run the way back with every daemon on the database stopped, in the reverse of its recorded
-- application order (docs/kubernetes/the-ways-back-a-rollback-runs.md, "The ways back a rollback runs"), only where this
-- migration is recorded and absent from the destination release. It drops only the nine snapshot
-- columns, the first-start marker (ten columns total) and this migration's version row.
-- Every saved text, run and other row stays as it was.
-- The preceding release ignores these columns, so the way back needs no work to drain or refuse.
-- A roll forward adds the snapshots again as unknown and the first-start marker as false; it
-- cannot recover the discarded selection or provenance. This way back precedes the step-run way
-- back where both are removed, before that way back folds the run rows.
--
-- begin;
-- alter table issues drop column if exists children_wait_pull_known,
--   drop column if exists children_wait_pull_repo, drop column if exists children_wait_pull_number;
-- alter table plan_tasks drop column if exists start_pull_known,
--   drop column if exists start_pull_repo, drop column if exists start_pull_number,
--   drop column if exists start_first;
-- alter table step_starts drop column if exists given_pull_known,
--   drop column if exists given_pull_repo, drop column if exists given_pull_number;
-- delete from schema_version where version = 20261211171401;
-- commit;
alter table issues
  add column children_wait_pull_known boolean not null default false,
  add column children_wait_pull_repo text not null default '',
  add column children_wait_pull_number integer not null default 0,
  add constraint issues_children_wait_pull_shape check (
    (children_wait_pull_repo = '' and children_wait_pull_number = 0)
    or (children_wait_pull_known and children_wait_pull_repo <> '' and children_wait_pull_number > 0));

alter table plan_tasks
  add column start_pull_known boolean not null default false,
  add column start_pull_repo text not null default '',
  add column start_pull_number integer not null default 0,
  add column start_first boolean not null default false,
  add constraint plan_tasks_start_pull_shape check (
    (start_pull_repo = '' and start_pull_number = 0)
    or (start_pull_known and start_pull_repo <> '' and start_pull_number > 0));

alter table step_starts
  add column given_pull_known boolean not null default false,
  add column given_pull_repo text not null default '',
  add column given_pull_number integer not null default 0,
  add constraint step_starts_given_pull_shape check (
    (given_pull_repo = '' and given_pull_number = 0)
    or (given_pull_known and given_pull_repo <> '' and given_pull_number > 0));
