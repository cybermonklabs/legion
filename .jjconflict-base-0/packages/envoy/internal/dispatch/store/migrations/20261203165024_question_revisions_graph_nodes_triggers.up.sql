-- replaces: 20261203165024_question_revisions_graph_nodes_triggers.up.sql sha256:bcbedd45f17be4edb275448d91b217ade340aaa08ff557dfe4397eb6ab10e889
-- replaces: 20261203165024_question_revisions_graph_nodes_triggers.up.sql sha256:ceafd920c251a29189db2adf5c99dc1f90be26f948bd86184d82c2fe5acd6621
-- 20261203165024_question_revisions_graph_nodes_triggers.up.sql — the question map's three
-- revision triggers on `graph_nodes`, which run graph_nodes_question_revisions() (20261203165018)
-- and move the keys of the thing an artifact, ask, comment or message node stands for, where a
-- write changes what a reader may see of it.
--
-- Shared revision rules, split rationale and supported schema histories:
-- 20261203165018_question_map_revisions.up.sql.
--
-- Locks: every statement is a `set` or `create or replace trigger`; no existing row is read or
-- rewritten. `create or replace trigger`
-- takes SHARE ROW EXCLUSIVE on `graph_nodes` alone (waits for writers only, never for readers),
-- under a 500ms `lock_timeout`. While its lock request waits for a writer already in flight, every
-- later writer of `graph_nodes` queues behind it. The bound keeps that queue to half a second, and
-- the runner then applies the migration again. A database that ran e46dcf5c's text of
-- 20261203165018 already holds these triggers, and `create or replace trigger` replaces each with
-- the same definition, so it boots.
--
-- It refuses and rewrites no stored row.

set local lock_timeout = '500ms';

create or replace trigger graph_nodes_question_revisions_inserted after insert on graph_nodes
  for each row when (new.visibility = 'author' and new.kind = any (array['artifact', 'ask', 'comment', 'message']))
  execute function graph_nodes_question_revisions();
create or replace trigger graph_nodes_question_revisions_changed after update on graph_nodes
  for each row when ((old.visibility is distinct from new.visibility
      or (old.made_by is distinct from new.made_by and (old.visibility = 'author' or new.visibility = 'author')))
    and (old.kind = any (array['artifact', 'ask', 'comment', 'message']) or new.kind = any (array['artifact', 'ask', 'comment', 'message'])))
  execute function graph_nodes_question_revisions();
create or replace trigger graph_nodes_question_revisions_deleted after delete on graph_nodes
  for each row when (old.visibility = 'author' and old.kind = any (array['artifact', 'ask', 'comment', 'message']))
  execute function graph_nodes_question_revisions();
