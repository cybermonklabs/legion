-- A task launch records that Dispatch refused its confirmation. Dispatch stores a launch only when it
-- confirms it, so the end of a process that a keyed start bound before such a refusal has no launch to
-- reach in Dispatch. The daemon clears the mark before each confirmation it sends. An end that Dispatch
-- answers with RUN_REPORT_NOT_FOUND is settled unsent only for a launch that ended here with the mark.
--
-- begin;
-- alter table task_agent_launches drop column confirm_refused;
-- delete from schema_version where version = 20270102113604;
-- commit;
alter table task_agent_launches add column confirm_refused boolean not null default false;
