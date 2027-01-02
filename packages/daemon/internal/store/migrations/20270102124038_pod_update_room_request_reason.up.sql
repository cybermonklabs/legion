-- Preserve the authorization for each controller replacement withdrawn for cluster room.
--
-- begin;
-- alter table pod_update_room drop column request_reason;
-- delete from schema_version where version = 20270102124038;
-- commit;
alter table pod_update_room add column request_reason text not null default '';
