-- begin;
-- alter table task_agent_launches drop column design_versions, drop column design_start_versions, drop column design_versions_at, drop column design_notice, drop column design_receipt_sources, drop column design_received_versions;
-- delete from schema_version where version = 20270102015958;
-- commit;
alter table task_agent_launches
    add column design_versions jsonb,
    add column design_start_versions jsonb,
    add column design_versions_at timestamptz,
    add column design_notice jsonb,
    add column design_receipt_sources uuid[],
    add column design_received_versions jsonb;
