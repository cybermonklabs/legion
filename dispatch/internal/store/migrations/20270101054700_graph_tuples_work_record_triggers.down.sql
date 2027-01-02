-- 20270101054700_graph_tuples_work_record_triggers.down.sql
--
-- The rollback an operator runs by hand, as the role the migration ran as. The last statement deletes
-- the migration's version row, so the next boot of a release that carries it applies it again.
set local lock_timeout = '2s';
drop trigger if exists graph_priority_members on public.graph_tuples;
drop trigger if exists graph_priority_members_exclusive on public.graph_tuples;
drop trigger if exists graph_step_link_insert on public.graph_tuples;
drop trigger if exists graph_step_link_update on public.graph_tuples;
drop trigger if exists graph_step_link_delete on public.graph_tuples;
delete from schema_migrations where version = 20270101054700;
