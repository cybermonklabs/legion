-- A base ancestry answer belongs to the passed head it was read for.
--
-- Stop the daemons before rolling back. The earlier release does not consume these reads.
--
-- begin;
-- delete from outbox where kind = 'base_ancestry_read';
-- delete from processed_events where source = 'outbox' and event_id like 'base-ancestry:%';
-- alter table plan_tasks drop column if exists passed_head_on_base;
-- delete from schema_version where version = 20261219223239;
-- commit;
alter table plan_tasks add column passed_head_on_base text not null default '';
delete from processed_events where source = 'outbox' and event_id like 'base-ancestry:%';
