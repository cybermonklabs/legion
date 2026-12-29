-- 20261221015410_backlink_counts_message_block_refs_triggers.up.sql: the marking triggers of
-- message_block_refs, one of the twelve relations the ask's kept inbound count reads
-- (20261221015400_backlink_counts gives the design).
--
-- Each of the twelve has its triggers in a migration of its own, 20261221015401 to 20261221015412
-- in the alphabetical order of the relations, so no migration transaction holds one of those
-- tables' locks while it waits for another's. Every statement here is a `set`, a `create trigger`
-- or an `alter table ... enable always trigger`, each of which locks message_block_refs alone and
-- reads no row, under a 500 ms `lock_timeout`, shorter than deadlock_timeout, so the migration
-- gives up first, applying nothing, and the runner applies it again. A `create trigger` or an
-- `enable always trigger` takes SHARE ROW EXCLUSIVE, which waits for writers only, never for
-- readers.
--
-- The triggers fire in every session, session_replication_role = replica included (ENABLE ALWAYS):
-- a write that passed them would leave an ask's kept count stale with no mark, so the count's
-- storage identity (refs' keptCountStorage) is empty while any of them is in another mode.
set local lock_timeout = '500ms';

create trigger backlink_mark_message_block_refs_insert after insert on public.message_block_refs
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_message_block_refs();
create trigger backlink_mark_message_block_refs_update after update on public.message_block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_message_block_refs();
create trigger backlink_mark_message_block_refs_delete after delete on public.message_block_refs
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_message_block_refs();
create trigger backlink_mark_message_block_refs_truncate before truncate on public.message_block_refs
  for each statement execute function public.backlink_mark_truncate();
alter table public.message_block_refs enable always trigger backlink_mark_message_block_refs_insert;
alter table public.message_block_refs enable always trigger backlink_mark_message_block_refs_update;
alter table public.message_block_refs enable always trigger backlink_mark_message_block_refs_delete;
alter table public.message_block_refs enable always trigger backlink_mark_message_block_refs_truncate;
