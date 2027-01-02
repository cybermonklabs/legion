-- 20270101054000_table_copies.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as, once the migration of each
-- copy is rolled back too: it loses how far they came. The last statement deletes the migration's
-- version row, so the next boot of a release that carries it applies it again.
set local lock_timeout = '500ms';
drop table if exists public.table_copy_open;
drop table if exists public.table_copies;
delete from schema_migrations where version = 20270101054000;
