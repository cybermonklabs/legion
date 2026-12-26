-- Keep the workspace setup result through launch retirement retries.
--
-- Stop every daemon sharing this database before rollback. The rollback drops the
-- local result while keeping the launch row and any retirement recorded by Dispatch.
--
-- begin;
-- alter table if exists task_agent_launches drop column if exists end_result;
-- delete from schema_version where version = 20261226020142;
-- commit;
alter table task_agent_launches
    add column end_result text not null default '',
    add constraint task_agent_launches_end_result_check check (end_result in ('', 'checkout_mismatch', 'workspace_unopenable'));
