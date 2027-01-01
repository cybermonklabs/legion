-- A task launch records whether the daemon saw its task settled: Dispatch holds a report of the launch that it
-- accepted, or another attempt took the task over. The launch itself ends only with its process, which can stay after
-- the report, so ended_at does not tell a worker that still works on its task from one that is done with it. The daemon
-- writes the mark at each read of the issue's workflow and takes it back when the launch is open again.
--
-- begin;
-- alter table task_agent_launches drop column settled;
-- delete from schema_version where version = 20261231224926;
-- commit;
alter table task_agent_launches add column settled boolean not null default false;
