-- A task launch records the branch its brief named, so a later launch of the task names the same
-- branch even after a plan version renames the task. A launch whose brief named the head branch of
-- a pull request records the empty string. A launch that existed before this file is marked: its
-- agent chose its branch, so each brief of that task tells the agent to stay on a branch that
-- already holds the task's pushed work.
--
-- begin;
-- alter table task_agent_launches drop column branch, drop column before_branches;
-- delete from schema_version where version = 20261231044700;
-- commit;
alter table task_agent_launches add column branch text;
alter table task_agent_launches add column before_branches boolean not null default true;
alter table task_agent_launches alter column before_branches set default false;
