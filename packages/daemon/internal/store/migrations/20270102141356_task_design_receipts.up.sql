-- begin;
-- alter table task_agent_launches drop column design_receipt_sources, drop column design_received_versions;
-- delete from schema_version where version = 20270102141356;
-- commit;
alter table task_agent_launches
    add column design_receipt_sources uuid[],
    add column design_received_versions jsonb;
