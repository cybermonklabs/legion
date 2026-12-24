-- The older daemon does not read this table and can run with it in place. A row names no tree, so
-- its write fence (20261222035058_tree_fence) is of the exclusive class: a write under a tree
-- scope runs again under the exclusive barrier. Way back, with all daemons sharing the database
-- stopped, discards the pending tmux stops:
--
-- begin;
-- drop table if exists pending_tmux_stops;
-- delete from schema_version where version = 20261224172119;
-- commit;
create table pending_tmux_stops (
    enrollment_id text primary key,
    project text not null,
    locator jsonb not null
);
create trigger pending_tmux_stops_tree_fence after insert or update or delete on pending_tmux_stops
  for each row execute function legion_tree_fence('exclusive');
create trigger pending_tmux_stops_truncate_fence before truncate on pending_tmux_stops
  for each statement execute function legion_tree_fence();
