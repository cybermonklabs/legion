-- 20261216015843_last_return.up.sql — the last head_failed return of a plan task (design row 1 of
-- dispatch://INFRA-3570, the repeated settlement).
--
-- plan_tasks.last_return_head and last_return_failing hold the head of the task's last head_failed
-- return and the failing checks that return has carried so far (workflow.Task.LastReturn, record's
-- LastReturn): a later head_failed at that head makes no second return, and a check that newly fails
-- there grows the list and is told to the worker. '' and an empty list are no return. The runner
-- clears both when the head of the task's own pull request moves. A carry of a plan (CarryPlan)
-- copies them with the task's counts, so a re-admission at the same head returns no second time.
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped and before the earlier image is pinned, in a rollback to a release that does not
-- hold this migration, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1,
-- in its place among the ways back of the rollback ("The ways back a rollback runs" in
-- docs/kubernetes.md). It drops the two columns: a later failure at the head of a task already
-- returned returns it again under the earlier release. Each statement runs again with no error.
--
-- begin;
-- alter table plan_tasks drop constraint if exists plan_tasks_last_return_check;
-- alter table plan_tasks drop column if exists last_return_failing;
-- alter table plan_tasks drop column if exists last_return_head;
-- delete from schema_version where version = 20261216015843;
-- commit;
alter table plan_tasks add column last_return_head text not null default '';
alter table plan_tasks add column last_return_failing text[] not null default '{}';
alter table plan_tasks add constraint plan_tasks_last_return_check
  check (last_return_head <> '' or cardinality(last_return_failing) = 0);
