-- 20261215212918_task_cancellations.up.sql — a task the workflow core cancels, and the disposition
-- that keeps its head (R16 and design row 1 of dispatch://INFRA-3570).
--
-- plan_tasks.state takes 'cancelled' (record.TaskCancelled): a task the core's cancel_task ended
-- with no merge and no pass. Only the commit of its disposition writes it (record's CancelTask), in
-- one transaction with that disposition, once the task's archival tag reaches its head on its
-- repository, so the record holds no cancellation without its tag.
--
-- task_dispositions is that disposition, one row for each cancelled task, keyed by the original task
-- (issue, generation, task): the opaque work id its archival tag names, the repository, the head,
-- the tag refs/tags/legion-cancelled/<work id>/<head> and the reason, the defect's text. It is a
-- table of its own that names no plan_tasks row, as plan_branches names none: a deletion of a plan
-- or of a task (DeletePlan, DeleteTasks) leaves the record of a tag Legion keeps on GitHub and
-- neither rewrites nor deletes, and a carry of a plan (CarryPlan), which copies plan_tasks by a list
-- of its columns, cannot drop a column of it unnoticed. Its checks hold the tag to the archival tag
-- of its own work id and head, the work id to a random (version 4) uuid, which names no issue key,
-- and the head to a full commit id.
--
-- The outbox kind task_cancel is the Go constant record.OutboxKindTaskCancel alone:
-- 20261207062440_drop_outbox_kinds removed the registry table and its foreign key. The release
-- before leaves task_cancel rows unrun: none of its lanes lists the kind (record.LaneKinds).
--
-- There is no down file. This directory keeps none, so the way back is the transaction that ends
-- this header, its last paragraph (migrations.WayBack). Run it with every project's daemon on that
-- database stopped and before the earlier image is pinned, in a rollback to a release that does
-- not hold this migration, through PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v
-- ON_ERROR_STOP=1, in its place among the ways back of the rollback ("The ways back a rollback
-- runs" in docs/kubernetes.md). It deletes every queued task_cancel row: a cancellation not yet
-- committed is lost, and its task stays as the record holds it. A cancelled task becomes stopped,
-- its stop's reason "cancelled: " and its disposition's reason: the one state of the release before
-- of a task that ended with neither a pass nor a merge and that nothing starts again on its own.
-- It drops task_dispositions: each archival tag stays on GitHub, and only its record goes. It
-- deletes this migration's schema_version row, so a roll forward applies this file again. Where
-- the rollback also runs the way back of 20261207062440_drop_outbox_kinds, run this block before
-- it: that way back restores a foreign key that refuses any queued task_cancel row with SQLSTATE
-- 23503. Each statement runs again with no error.
--
-- begin;
-- delete from outbox where kind = 'task_cancel';
-- do $$ begin
--   if to_regclass('task_dispositions') is not null then
--     update plan_tasks t set state = 'stopped', stopped_reason = 'cancelled: ' || d.reason
--       from task_dispositions d
--       where t.state = 'cancelled' and d.issue = t.issue and d.generation = t.generation and d.task = t.task;
--   end if;
-- end $$;
-- update plan_tasks set state = 'stopped', stopped_reason = 'cancelled' where state = 'cancelled';
-- drop table if exists task_dispositions;
-- alter table plan_tasks drop constraint if exists plan_tasks_state_check;
-- alter table plan_tasks add constraint plan_tasks_state_check
--   check (state in ('waiting', 'running', 'held', 'passed', 'done', 'stopped', 'left'));
-- delete from schema_version where version = 20261215212918;
-- commit;
alter table plan_tasks drop constraint if exists plan_tasks_state_check;
alter table plan_tasks add constraint plan_tasks_state_check
  check (state in ('waiting', 'running', 'held', 'passed', 'done', 'stopped', 'left', 'cancelled'));

create table task_dispositions (
  issue text not null,
  generation bigint not null check (generation >= 0),
  task text not null check (task <> ''),
  work_id text not null unique
    check (work_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'),
  repository text not null check (repository <> ''),
  head text not null check (head ~ '^[0-9a-f]{40}$'),
  tag text not null,
  reason text not null check (btrim(reason) <> ''),
  cancelled_at timestamptz not null,
  primary key (issue, generation, task),
  constraint task_dispositions_tag_check check (tag = 'refs/tags/legion-cancelled/' || work_id || '/' || head)
);
