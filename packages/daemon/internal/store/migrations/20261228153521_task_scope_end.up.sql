-- Keep proof that the task scope ended apart from the worker's exit time.
--
-- It carries no way back: rollback leaves the new nullable column and its evidence in place.
alter table task_agent_launches add column scope_end jsonb;
