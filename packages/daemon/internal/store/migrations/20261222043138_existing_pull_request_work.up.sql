-- A plan copied without its run keeps the work the owner gave it.
--
-- Run the way back with every daemon on the database stopped, in reverse application order
-- (docs/kubernetes/the-ways-back-a-rollback-runs.md). The destination release does not
-- interpret a task as work on an existing pull request. Stop those tasks before rolling
-- back so that the older daemon does not resume them as ordinary plan tasks.
-- Rolling forward restores the columns but not the discarded identities.
--
-- begin;
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'merge-returned';
-- alter table plan_tasks drop column if exists work_repo, drop column if exists work_number;
-- alter table issues drop column if exists opened_for_repo, drop column if exists opened_for_number;
-- delete from schema_version where version = 20261222043138;
-- commit;
alter table issues
  add column opened_for_repo text not null default '',
  add column opened_for_number bigint not null default 0,
  add constraint issues_opened_for_shape check (
    (opened_for_repo = '' and opened_for_number = 0)
    or (opened_for_repo <> '' and opened_for_number between 1 and 999999999));

alter table plan_tasks
  add column work_repo text not null default '',
  add column work_number bigint not null default 0,
  add constraint plan_tasks_work_shape check (
    (work_repo = '' and work_number = 0)
    or (work_repo <> '' and work_number between 1 and 999999999));
