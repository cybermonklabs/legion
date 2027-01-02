-- Drops a queue of texts to index again. No program reads it. Each row was copied into refs_forms_owed by
-- 20270101050002, and each newer one went to both.
--
-- No .down.sql: no release at or above the rollback floor reads the table.
set local lock_timeout = '3s';

-- vX.Y.Z stopped using refs_decisions_forms_seed_owed.
-- squawk-ignore ban-drop-table
drop table public.refs_decisions_forms_seed_owed;
