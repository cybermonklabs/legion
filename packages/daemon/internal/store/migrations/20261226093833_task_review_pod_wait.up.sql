-- begin;
-- alter table task_agent_launches drop column review_wait_pod_uid;
-- delete from schema_version where version = 20261226093833;
-- commit;
alter table task_agent_launches add column review_wait_pod_uid text not null default '';
