-- 20261208231848_step_run_waits.up.sql — a declared wait belongs to its stored step run.
--
-- This migration follows 20261207052831_step_runs. It does not change that migration.
-- declared_wait holds the daemon's wait id, text, declaration and wake times, session,
-- taken entry and delivery, and the last end and its cause. The enclosing six-column run
-- key supplies the task, attempt, role and claim. Claim writes cannot restore or clear it.
-- Replacement writes a new id; every end compares both the stored run key and that id.
-- A wait_time start carries waitId through pending_task_deliveries.wait_id, so a delayed
-- timer task cannot end a replacement wait after a restart.
--
-- All daemons of one database move together. The preceding release does not know wait_due,
-- the waitId supervise member, the pending delivery column or the wait_time wake kind.
-- Rollback discards declarations and their timers, but keeps already queued wake tasks as
-- ordinary backstop tasks. Workers then use the preceding release's reminder behavior.
-- Run this way back with every daemon stopped, after 20261210084214_legacy_reviewer_runs and
-- 20261209072212_children_wait_owner, and before 20261207052831_step_runs, each only where
-- recorded and absent from the destination release. Follow
-- docs/rollbacks/20261207052831_step_runs.md#release-rollback-order: finish this release's ways
-- back before older main releases, including 20261208143936_step_commits. The matching rollback
-- page holds the same block. A roll forward adds empty wait storage.
--
-- begin;
-- delete from outbox where kind = 'wait_due';
-- update outbox set payload = jsonb_set(payload - 'wakeDetail', '{wakeKind}', '"backstop"') where kind = 'supervise' and payload->>'wakeKind' = 'wait_time';
-- update outbox set payload = payload - 'waitId' where kind = 'supervise' and payload ? 'waitId';
-- update pod_resumes set kind = 'backstop' where kind = 'wait_time';
-- delete from outbox_kinds where kind = 'wait_due';
-- alter table pending_task_deliveries drop column if exists wait_id;
-- drop index if exists step_starts_wait_id;
-- alter table step_starts drop column if exists declared_wait;
-- delete from schema_version where version = 20261208231848;
-- commit;
alter table step_starts add column declared_wait jsonb
  check (declared_wait is null or jsonb_typeof(declared_wait) = 'object');
create unique index step_starts_wait_id on step_starts ((declared_wait->>'id'))
  where declared_wait is not null;
alter table pending_task_deliveries add column wait_id text not null default '';
insert into outbox_kinds (kind) values ('wait_due') on conflict do nothing;
