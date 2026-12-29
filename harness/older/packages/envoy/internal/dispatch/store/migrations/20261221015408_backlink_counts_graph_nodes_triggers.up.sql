-- 20261221015408_backlink_counts_graph_nodes_triggers.up.sql: the marking triggers of graph_nodes,
-- one of the twelve relations the ask's kept inbound count reads (20261221015400_backlink_counts
-- gives the design).
--
-- Each of the twelve has its triggers in a migration of its own, 20261221015401 to 20261221015412
-- in the alphabetical order of the relations, so no migration transaction holds one of those
-- tables' locks while it waits for another's. Every statement here is a `set`, a `create trigger`
-- or an `alter table ... enable always trigger`, each of which locks graph_nodes alone and reads no
-- row, under a 500 ms `lock_timeout`, shorter than deadlock_timeout, so the migration gives up
-- first, applying nothing, and the runner applies it again. A `create trigger` or an `enable always
-- trigger` takes SHARE ROW EXCLUSIVE, which waits for writers only, never for readers.
--
-- The triggers fire in every session, session_replication_role = replica included (ENABLE ALWAYS):
-- a write that passed them would leave an ask's kept count stale with no mark, so the count's
-- storage identity (refs' keptCountStorage) is empty while any of them is in another mode.
set local lock_timeout = '500ms';

create trigger backlink_mark_graph_nodes_insert after insert on public.graph_nodes
  for each row when (new.visibility = 'author' or (new.kind = 'block' and new.state <> 'gone') or new.kind = 'attribute')
  execute function public.backlink_mark_graph_nodes();
create trigger backlink_mark_graph_nodes_update after update on public.graph_nodes
  for each row when (((old.visibility = 'author' or new.visibility = 'author')
      and (old.kind is distinct from new.kind or old.id is distinct from new.id or old.visibility is distinct from new.visibility or old.made_by is distinct from new.made_by))
    or ((old.kind = 'block' or new.kind = 'block')
      and (old.kind is distinct from new.kind or old.id is distinct from new.id or coalesce(old.state <> 'gone', false) is distinct from coalesce(new.state <> 'gone', false)))
    or ((old.kind = 'attribute' or new.kind = 'attribute')
      and (old.kind is distinct from new.kind or old.id is distinct from new.id or old.state is distinct from new.state or old.attributes is distinct from new.attributes)))
  execute function public.backlink_mark_graph_nodes();
create trigger backlink_mark_graph_nodes_delete after delete on public.graph_nodes
  for each row when (old.visibility = 'author' or (old.kind = 'block' and old.state <> 'gone') or old.kind = 'attribute')
  execute function public.backlink_mark_graph_nodes();
create trigger backlink_mark_graph_nodes_truncate before truncate on public.graph_nodes
  for each statement execute function public.backlink_mark_truncate();
alter table public.graph_nodes enable always trigger backlink_mark_graph_nodes_insert;
alter table public.graph_nodes enable always trigger backlink_mark_graph_nodes_update;
alter table public.graph_nodes enable always trigger backlink_mark_graph_nodes_delete;
alter table public.graph_nodes enable always trigger backlink_mark_graph_nodes_truncate;
