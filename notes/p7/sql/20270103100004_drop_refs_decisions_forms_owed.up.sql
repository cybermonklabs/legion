-- Drops a queue of texts to index again. No program reads it. Each row was copied into refs_forms_owed by
-- 20270101050002, and each newer one went to both.
--
-- No .down.sql: no release at or above the rollback floor reads the table.
set local lock_timeout = '3s';

-- No trigger runs this function since 20270101050004.
-- squawk-ignore ban-drop-function
drop function public.refs_decisions_forms_owe_inserted_comment_block_refs();
-- vX.Y.Z stopped using refs_decisions_forms_owed.
-- squawk-ignore ban-drop-table
drop table public.refs_decisions_forms_owed;
