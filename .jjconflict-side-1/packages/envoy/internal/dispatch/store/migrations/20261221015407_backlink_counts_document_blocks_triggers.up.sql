-- 20261221015407_backlink_counts_document_blocks_triggers.up.sql: the marking triggers of
-- document_blocks, one of the twelve relations the ask's kept inbound count reads
-- (20261221015400_backlink_counts gives the design).
--
-- Each of the twelve has its triggers in a migration of its own, 20261221015401 to 20261221015412
-- in the alphabetical order of the relations, so no migration transaction holds one of those
-- tables' locks while it waits for another's. Every statement here is a `set`, a `create trigger`
-- or an `alter table ... enable always trigger`, each of which locks document_blocks alone and
-- reads no row, under a 500 ms `lock_timeout`, shorter than deadlock_timeout, so the migration
-- gives up first, applying nothing, and the runner applies it again. A `create trigger` or an
-- `enable always trigger` takes SHARE ROW EXCLUSIVE, which waits for writers only, never for
-- readers.
--
-- The triggers fire in every session, session_replication_role = replica included (ENABLE ALWAYS):
-- a write that passed them would leave an ask's kept count stale with no mark, so the count's
-- storage identity (refs' keptCountStorage) is empty while any of them is in another mode.
set local lock_timeout = '500ms';

create trigger backlink_mark_document_blocks_insert after insert on public.document_blocks
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_document_blocks();
create trigger backlink_mark_document_blocks_update after update on public.document_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_document_blocks();
create trigger backlink_mark_document_blocks_delete after delete on public.document_blocks
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_document_blocks();
create trigger backlink_mark_document_blocks_truncate before truncate on public.document_blocks
  for each statement execute function public.backlink_mark_truncate();
alter table public.document_blocks enable always trigger backlink_mark_document_blocks_insert;
alter table public.document_blocks enable always trigger backlink_mark_document_blocks_update;
alter table public.document_blocks enable always trigger backlink_mark_document_blocks_delete;
alter table public.document_blocks enable always trigger backlink_mark_document_blocks_truncate;
