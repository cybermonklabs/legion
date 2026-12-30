-- begin;
-- alter table pending_task_deliveries drop column github_lease_role;
-- delete from schema_version where version = 20261230131714;
-- commit;
alter table pending_task_deliveries
  add column github_lease_role text not null default '';
