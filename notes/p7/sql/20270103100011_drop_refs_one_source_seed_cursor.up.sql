-- Drops the place that the seed of refs_one_source_seed_owed had reached. No program reads it.
--
-- No .down.sql: no release at or above the rollback floor reads the table.
set local lock_timeout = '3s';

-- vX.Y.Z stopped using refs_one_source_seed_cursor.
-- squawk-ignore ban-drop-table
drop table public.refs_one_source_seed_cursor;
