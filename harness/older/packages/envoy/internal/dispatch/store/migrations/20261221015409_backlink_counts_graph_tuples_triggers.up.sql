-- 20261221015409_backlink_counts_graph_tuples_triggers.up.sql: the marking triggers of
-- graph_tuples, one of the twelve relations the ask's kept inbound count reads
-- (20261221015400_backlink_counts gives the design).
--
-- Each of the twelve has its triggers in a migration of its own, 20261221015401 to 20261221015412
-- in the alphabetical order of the relations, so no migration transaction holds one of those
-- tables' locks while it waits for another's. Every statement here is a `set`, a `create trigger`
-- or an `alter table ... enable always trigger`, each of which locks graph_tuples alone and reads
-- no row, under a 500 ms `lock_timeout`, shorter than deadlock_timeout, so the migration gives up
-- first, applying nothing, and the runner applies it again. A `create trigger` or an `enable always
-- trigger` takes SHARE ROW EXCLUSIVE, which waits for writers only, never for readers.
--
-- The triggers fire in every session, session_replication_role = replica included (ENABLE ALWAYS):
-- a write that passed them would leave an ask's kept count stale with no mark, so the count's
-- storage identity (refs' keptCountStorage) is empty while any of them is in another mode.
set local lock_timeout = '500ms';

create trigger backlink_mark_graph_tuples_insert after insert on public.graph_tuples
  for each row when ((new.to_kind in ('ask', 'ask_block') and new.kind not in ('in_document', 'part_of', 'replies_to')) or (new.kind = 'attribute_of' and new.to_kind = 'supertag'))
  execute function public.backlink_mark_graph_tuples();
create trigger backlink_mark_graph_tuples_update after update on public.graph_tuples
  for each row when (((old.to_kind in ('ask', 'ask_block') and old.kind not in ('in_document', 'part_of', 'replies_to')) or (old.kind = 'attribute_of' and old.to_kind = 'supertag') or (new.to_kind in ('ask', 'ask_block') and new.kind not in ('in_document', 'part_of', 'replies_to')) or (new.kind = 'attribute_of' and new.to_kind = 'supertag'))
    and (old.seq is distinct from new.seq or old.from_kind is distinct from new.from_kind or old.from_id is distinct from new.from_id or old.kind is distinct from new.kind or old.to_kind is distinct from new.to_kind or old.to_id is distinct from new.to_id or old.asserted is distinct from new.asserted))
  execute function public.backlink_mark_graph_tuples();
create trigger backlink_mark_graph_tuples_delete after delete on public.graph_tuples
  for each row when ((old.to_kind in ('ask', 'ask_block') and old.kind not in ('in_document', 'part_of', 'replies_to')) or (old.kind = 'attribute_of' and old.to_kind = 'supertag'))
  execute function public.backlink_mark_graph_tuples();
create trigger backlink_mark_graph_tuples_truncate before truncate on public.graph_tuples
  for each statement execute function public.backlink_mark_truncate();
alter table public.graph_tuples enable always trigger backlink_mark_graph_tuples_insert;
alter table public.graph_tuples enable always trigger backlink_mark_graph_tuples_update;
alter table public.graph_tuples enable always trigger backlink_mark_graph_tuples_delete;
alter table public.graph_tuples enable always trigger backlink_mark_graph_tuples_truncate;
