-- A qualified need retains the other issue's task block identity even if a later plan reuses
-- the task's slug. Rows predating the feature have no qualified needs to carry forward.
-- The same release adds a kind of notice, qualified-need-held (record.validNoticeKinds), and a
-- source of processed_events of the same name; it changes no outbox kind for either. The earlier
-- daemon decodes outbox payloads strictly and does not know that notice kind, so the way back
-- deletes each such notice not yet sent; it reads no qualified-need-held mark, so those stay.
-- The way back discards these references, so finish work with qualified needs before an older
-- daemon serves the database. See docs/rollbacks/20261222064211_qualified_needs.md.
--
-- begin;
-- delete from outbox where kind = 'notice' and payload->>'kind' = 'qualified-need-held';
-- alter table if exists plan_tasks drop column if exists qualified_needs;
-- delete from schema_version where version = 20261222064211;
-- commit;
alter table plan_tasks add column qualified_needs jsonb not null default '[]'::jsonb;
create index plan_tasks_qualified_needs on plan_tasks using gin (qualified_needs jsonb_path_ops)
  where qualified_needs <> '[]'::jsonb;
