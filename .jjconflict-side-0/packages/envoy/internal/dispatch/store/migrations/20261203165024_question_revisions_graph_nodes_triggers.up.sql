-- replaces: 20261203165024_question_revisions_graph_nodes_triggers.up.sql sha256:bcbedd45f17be4edb275448d91b217ade340aaa08ff557dfe4397eb6ab10e889
-- replaces: 20261203165024_question_revisions_graph_nodes_triggers.up.sql sha256:ceafd920c251a29189db2adf5c99dc1f90be26f948bd86184d82c2fe5acd6621
-- replaces: 20261203165024_question_revisions_graph_nodes_triggers.up.sql sha256:ba61d54459373d398c5308406b1e21e33c25e70819bb3aa1ae300cb3d6d0350a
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
