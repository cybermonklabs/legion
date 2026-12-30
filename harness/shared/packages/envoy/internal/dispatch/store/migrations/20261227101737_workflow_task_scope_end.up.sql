-- Preserve exact scope proof independently of the recorded launch end time.
--
-- It carries no way back: rollback leaves the new nullable column and its evidence in place.
alter table workflow_run_launches add column scope_end jsonb;
