-- 20270101055000_graph_store_copy_functions.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as, once the migration after it
-- is rolled back: its triggers call these functions. The last statement deletes the migration's version
-- row, so the next boot of a release that carries it applies it again.
drop function if exists public.graph_copy_store_node(), public.graph_copy_store_tuples();
delete from schema_migrations where version = 20270101055000;
