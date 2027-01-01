-- Dropping this column erases the checkout name recorded for a Sandbox launch that began in
-- its own worktree. An older daemon restarts the attempt in the shared issue checkout, leaving
-- any unpushed work in the assigned worktree.
--
-- begin;
-- alter table task_agent_launches drop column sandbox_worktree;
-- delete from schema_version where version = 20270101050546;
-- commit;
alter table task_agent_launches add column sandbox_worktree text not null default '';
