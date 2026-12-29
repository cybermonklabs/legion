-- 20261221015400_backlink_counts.up.sql: the tables of an ask's inbound count kept across
-- requests, and the functions its marking triggers run (20261221015401 to 20261221015412 make the
-- triggers, one migration per relation).
--
-- Why it exists. The read of one ask (GET /api/v1/asks/{id}) and every list of asks count what
-- references each ask with refs.backlinkCountSQL, twelve arms over the reference tables, on every
-- read, and that statement is most of the ask read's server time in production. The count changes
-- far less often than it is read, so a worker counts an ask again after a write that changes what
-- the count reads and stores the result; a read answers the stored count only where it is exact
-- for the read's own snapshot, and otherwise runs the statement as before (refs' kept counts).
--
-- The tables:
--
--   - backlink_counts, one row per counted node: its kind and id (an ask), the definition it was
--     counted under (a hash of the statement and everything the build binds it with), the
--     storage identity at the count's snapshot, the count for a reader who sees no node reserved
--     for its author (count), and for each reader key whose own such nodes change the count, the
--     difference (keys and deltas, in step, keys sorted). A key is 'a' and an author as
--     graphstore.AuthorKeySQL renders it, or 'c' and a credential as graphstore.CredentialKeySQL
--     renders it, for a kind whose predicate compares the whole credential.
--   - backlink_marks, one row for each ask a write statement changed what the count reads of:
--     the changed rows name the ask themselves, as a link to it or to one of its parts. Only the
--     triggers write one, an insert that waits on no other writer, and only the worker deletes
--     one, in the transaction that stores the count it covers.
--   - backlink_pending, one row for each change whose asks are found only through other rows: a
--     node another transaction may link to at the same moment (graph_node, kind:id), a block row
--     of a comment, a message or an ask that came to hold a position or lost it (comment_block_row,
--     message_block_row, ask_block_row, item id/block id), a document block's node and type
--     (document_block), an artifact's id and ref_key (artifact), a link to an ask's part whose id
--     names no ask (ask_block_target), and everything (a TRUNCATE, an attribute node or an
--     attribute_of tuple, which block_pointer_targets reads). The worker turns each into marks of
--     the asks it reaches in its own snapshot, after the write has committed, and deletes it in
--     the same transaction; a lookup inside the writer's transaction would miss a link another
--     transaction commits at the same moment. Until then a read expands it in the read's own
--     snapshot the same way (refs' keptPendingReach) and treats the asks it reaches as marked; an
--     everything, or more pending rows than a read expands, it treats as a mark of every ask.
--   - backlink_count_epochs, one row: the worker raises it when it takes an everything, and the
--     storage identity reads it, so every count stored before is another storage's.
--
-- A read answers an ask's stored count where its row's definition is the read's build's, its
-- storage is the storage identity in the read's snapshot, and the snapshot holds no mark of the ask
-- and no pending row that reaches it. The storage identity (refs' keptCountStorage,
-- store.StorageIdentity) hashes the oid and file node of the twelve relations and of these four
-- tables, every column of the twelve, the oid and xmin of each marking trigger and guard in mode A
-- with its function and of the functions the triggers call, the oid, xmin and definition of the
-- three functions the count calls, and the epoch; it is
-- empty while a trigger is missing or in another mode, while one of the twelve has a child table,
-- while one of the sixteen is unlogged, which a crash would empty with no mark, or where the
-- snapshot names a file node other than the one a table stands in, as after a TRUNCATE or a
-- rewriting ALTER TABLE that committed after it. The worker stores nothing while the triggers'
-- and the functions' definitions are not the build's own (refs' keptCountManifest), so a trigger
-- replaced by one that misses a write is never counted under. The worker counts an ask under
-- REPEATABLE READ and deletes the marks its snapshot holds; two workers that count one ask from two
-- snapshots both write its row, and a count whose snapshot is older than the other's commit fails
-- with 40001, so a count never replaces one counted later and the marks it did not see stay. The
-- worker never deletes a row of backlink_counts, whose row is what two such counts meet on.
--
-- A count is exact only while every write since it left its mark, so these four tables change
-- only through the worker: the guards below refuse a delete, an update or a TRUNCATE of a mark,
-- a pending row or a count, and any write of the epoch but a rise, unless the transaction set
-- dispatch.backlink_counts_worker to on, as the worker does.
-- Anyone may add a mark, and a count of an ask that holds none: the worker never deletes a count,
-- so a count copied in from a dump of the same storage meets the row of its ask, and one of
-- another storage is never read. A restore with --clean gives each table another oid; a data-only
-- restore with --disable-triggers leaves the guards and the marking triggers in mode O; either
-- changes the storage identity.
--
-- The marks' and the pending rows' vacuum settings are search_coverage_deltas'
-- (20261124011834): the worker deletes each as soon as it counts it, so the dead rows grow while
-- the live ones stay near zero.
--
-- Every name in these functions is written with its schema and every function they call with
-- pg_catalog, since a trigger runs under its writer's search_path, which a data-only restore sets
-- empty; unnest of two arrays is a FROM-clause form, not a function, and takes no schema. Each
-- notifies dispatch_backlink_marks where it wrote a row, which wakes each process's worker at the
-- writer's commit.
--
-- What it locks. Every statement makes a table, an index, a row of a table it made, or a
-- function, so it takes no lock a writer of the server waits on.
--
-- During a roll and after one. The release before this one neither reads nor writes these
-- tables, and the triggers are the database's, so its writes leave their marks as well. Rolled
-- back past this release, the triggers stay and keep writing marks that no worker takes, one for
-- each write of a link to an ask, until a release with the worker runs again.
--
-- A logical-replication apply into the twelve relations fires row triggers and no statement
-- trigger, so it marks only through the row triggers of graph_nodes and graph_tuples and leaves
-- no mark of the other ten: after one, insert ('everything', '') into backlink_pending.

create table public.backlink_counts (
  target_kind text not null,
  target_id text not null,
  definition text not null,
  storage text not null,
  count bigint not null,
  keys text[] not null,
  deltas bigint[] not null,
  counted_at timestamptz not null,
  primary key (target_kind, target_id)
);

create table public.backlink_marks (
  id bigint generated always as identity primary key,
  target_kind text not null,
  target_id text not null
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);
create index backlink_marks_target on public.backlink_marks (target_kind, target_id);

create table public.backlink_pending (
  id bigint generated always as identity primary key,
  kind text not null,
  key text not null
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);

create table public.backlink_count_epochs (
  id boolean primary key default true check (id),
  epoch bigint not null
);
insert into public.backlink_count_epochs (epoch) values (0);

-- The guards (above). Each is a statement trigger that runs before the write, in every session.
create function public.backlink_counts_guard() returns trigger
language plpgsql as $$
begin
  if pg_catalog.current_setting('dispatch.backlink_counts_worker', true) is distinct from 'on' then
    raise exception 'only the kept backlink counts'' worker may % on %', pg_catalog.lower(tg_op), tg_table_name;
  end if;
  return null;
end $$;
create trigger backlink_marks_guard before update or delete or truncate on public.backlink_marks
  for each statement execute function public.backlink_counts_guard();
create trigger backlink_pending_guard before update or delete or truncate on public.backlink_pending
  for each statement execute function public.backlink_counts_guard();
create trigger backlink_counts_guard before update or delete or truncate on public.backlink_counts
  for each statement execute function public.backlink_counts_guard();
create trigger backlink_count_epochs_guard before insert or update or delete or truncate on public.backlink_count_epochs
  for each statement execute function public.backlink_counts_guard();

-- The epoch only rises, so a count stored under an earlier one never matches again.
create function public.backlink_count_epochs_rise() returns trigger
language plpgsql as $$
begin
  if new.epoch <= old.epoch then
    raise exception 'the kept backlink counts'' epoch only rises';
  end if;
  return new;
end $$;
create trigger backlink_count_epochs_rise before update on public.backlink_count_epochs
  for each row execute function public.backlink_count_epochs_rise();

alter table public.backlink_marks enable always trigger backlink_marks_guard;
alter table public.backlink_pending enable always trigger backlink_pending_guard;
alter table public.backlink_counts enable always trigger backlink_counts_guard;
alter table public.backlink_count_epochs enable always trigger backlink_count_epochs_guard;
alter table public.backlink_count_epochs enable always trigger backlink_count_epochs_rise;

-- The ask a part's node id names: `ask/<ask id>#<block id>`, the id refs' item block index writes
-- into ask_blocks.node_id from the ask's own id and never rewrites, and null for any other id.
create function public.backlink_ask_of_part(node_id text) returns text
language sql immutable parallel safe as $$
  select case when $1 like 'ask/%#%' then pg_catalog.split_part(pg_catalog.substr($1, 5), '#', 1) end
$$;

-- Marks each ask the links to (kinds[i], ids[i]) name: an ask by its id, a part of one by the ask
-- its id names and by the ask an ask_blocks row of that node id belongs to. A part whose id names
-- no ask is pending, since a row naming its ask can commit at the same moment.
create function public.backlink_mark_links(p_kinds text[], p_ids text[]) returns void
language plpgsql as $$
declare
  marked bigint;
  pending bigint;
begin
  if p_ids is null then
    return;
  end if;
  insert into public.backlink_marks (target_kind, target_id)
  select distinct 'ask', a.ask
  from (
    select case when t.kind = 'ask' then t.id else public.backlink_ask_of_part(t.id) end as ask
    from unnest(p_kinds, p_ids) as t (kind, id)
    union all
    select p.ask_id::text
    from unnest(p_kinds, p_ids) as t (kind, id)
    join public.ask_blocks p on p.node_id = t.id
    where t.kind = 'ask_block'
  ) a
  where a.ask is not null;
  get diagnostics marked = row_count;
  insert into public.backlink_pending (kind, key)
  select distinct 'ask_block_target', t.id
  from unnest(p_kinds, p_ids) as t (kind, id)
  where t.kind = 'ask_block' and public.backlink_ask_of_part(t.id) is null;
  get diagnostics pending = row_count;
  if marked + pending > 0 then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
end $$;

-- Records a pending row of kind for each distinct key.
create function public.backlink_mark_pending(p_kind text, p_keys text[]) returns void
language plpgsql as $$
declare
  pending bigint;
begin
  insert into public.backlink_pending (kind, key)
  select distinct p_kind, k.key from pg_catalog.unnest(p_keys) as k (key) where k.key is not null;
  get diagnostics pending = row_count;
  if pending > 0 then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
end $$;

-- Before a TRUNCATE of any of the twelve relations: everything.
create function public.backlink_mark_truncate() returns trigger
language plpgsql as $$
begin
  perform public.backlink_mark_pending('everything', array['']);
  return null;
end $$;

-- The trigger function of each relation, each reading its statement's transition rows (or, on
-- graph_nodes and graph_tuples, the one row its WHEN let through). An update counts only the rows
-- whose columns the count reads changed, both ways and as a multiset, so an update of a column the
-- count does not read leaves no mark.

-- ask_block_refs: the asks its changed rows name, by ask_id, block_id, from_node, kind, to_id,
-- to_kind.
create function public.backlink_mark_ask_block_refs() returns trigger language plpgsql as $$
declare
  kinds text[];
  ids text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.ask_id, r.block_id, r.from_node, r.kind, r.to_id, r.to_kind from new_rows r
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.ask_id, r.block_id, r.from_node, r.kind, r.to_id, r.to_kind from old_rows r
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  else
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      (select r.ask_id, r.block_id, r.from_node, r.kind, r.to_id, r.to_kind from old_rows r except all select r.ask_id, r.block_id, r.from_node, r.kind, r.to_id, r.to_kind from new_rows r)
      union all
      (select r.ask_id, r.block_id, r.from_node, r.kind, r.to_id, r.to_kind from new_rows r except all select r.ask_id, r.block_id, r.from_node, r.kind, r.to_id, r.to_kind from old_rows r)
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  end if;
  perform public.backlink_mark_links(kinds, ids);
  return null;
end $$;

-- block_refs: the asks its changed rows name, by artifact_id, from_node, kind, node_address,
-- node_kind, to_id, to_kind, to_types.
create function public.backlink_mark_block_refs() returns trigger language plpgsql as $$
declare
  kinds text[];
  ids text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.artifact_id, r.from_node, r.kind, r.node_address, r.node_kind, r.to_id, r.to_kind, r.to_types from new_rows r
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.artifact_id, r.from_node, r.kind, r.node_address, r.node_kind, r.to_id, r.to_kind, r.to_types from old_rows r
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  else
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      (select r.artifact_id, r.from_node, r.kind, r.node_address, r.node_kind, r.to_id, r.to_kind, r.to_types from old_rows r except all select r.artifact_id, r.from_node, r.kind, r.node_address, r.node_kind, r.to_id, r.to_kind, r.to_types from new_rows r)
      union all
      (select r.artifact_id, r.from_node, r.kind, r.node_address, r.node_kind, r.to_id, r.to_kind, r.to_types from new_rows r except all select r.artifact_id, r.from_node, r.kind, r.node_address, r.node_kind, r.to_id, r.to_kind, r.to_types from old_rows r)
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  end if;
  perform public.backlink_mark_links(kinds, ids);
  return null;
end $$;

-- comment_block_refs: the asks its changed rows name, by block_id, comment_id, from_node, kind,
-- to_id, to_kind.
create function public.backlink_mark_comment_block_refs() returns trigger language plpgsql as $$
declare
  kinds text[];
  ids text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.block_id, r.comment_id, r.from_node, r.kind, r.to_id, r.to_kind from new_rows r
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.block_id, r.comment_id, r.from_node, r.kind, r.to_id, r.to_kind from old_rows r
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  else
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      (select r.block_id, r.comment_id, r.from_node, r.kind, r.to_id, r.to_kind from old_rows r except all select r.block_id, r.comment_id, r.from_node, r.kind, r.to_id, r.to_kind from new_rows r)
      union all
      (select r.block_id, r.comment_id, r.from_node, r.kind, r.to_id, r.to_kind from new_rows r except all select r.block_id, r.comment_id, r.from_node, r.kind, r.to_id, r.to_kind from old_rows r)
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  end if;
  perform public.backlink_mark_links(kinds, ids);
  return null;
end $$;

-- message_block_refs: the asks its changed rows name, by block_id, from_node, kind, message_id,
-- to_id, to_kind.
create function public.backlink_mark_message_block_refs() returns trigger language plpgsql as $$
declare
  kinds text[];
  ids text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.block_id, r.from_node, r.kind, r.message_id, r.to_id, r.to_kind from new_rows r
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.block_id, r.from_node, r.kind, r.message_id, r.to_id, r.to_kind from old_rows r
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  else
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      (select r.block_id, r.from_node, r.kind, r.message_id, r.to_id, r.to_kind from old_rows r except all select r.block_id, r.from_node, r.kind, r.message_id, r.to_id, r.to_kind from new_rows r)
      union all
      (select r.block_id, r.from_node, r.kind, r.message_id, r.to_id, r.to_kind from new_rows r except all select r.block_id, r.from_node, r.kind, r.message_id, r.to_id, r.to_kind from old_rows r)
    ) c where c.to_kind in ('ask', 'ask_block')) c;
  end if;
  perform public.backlink_mark_links(kinds, ids);
  return null;
end $$;

-- refs: the asks its changed rows name, by from_kind, from_id, to_kind, to_id, kind, but for a
-- row of a kind the count leaves out ('part_of', 'replies_to').
create function public.backlink_mark_refs() returns trigger language plpgsql as $$
declare
  kinds text[];
  ids text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.from_kind, r.from_id, r.to_kind, r.to_id, r.kind from new_rows r
    ) c where c.to_kind in ('ask', 'ask_block') and c.kind not in ('part_of', 'replies_to')) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      select r.from_kind, r.from_id, r.to_kind, r.to_id, r.kind from old_rows r
    ) c where c.to_kind in ('ask', 'ask_block') and c.kind not in ('part_of', 'replies_to')) c;
  else
    select pg_catalog.array_agg(c.to_kind), pg_catalog.array_agg(c.to_id) into kinds, ids
    from (select distinct c.to_kind, c.to_id from (
      (select r.from_kind, r.from_id, r.to_kind, r.to_id, r.kind from old_rows r except all select r.from_kind, r.from_id, r.to_kind, r.to_id, r.kind from new_rows r)
      union all
      (select r.from_kind, r.from_id, r.to_kind, r.to_id, r.kind from new_rows r except all select r.from_kind, r.from_id, r.to_kind, r.to_id, r.kind from old_rows r)
    ) c where c.to_kind in ('ask', 'ask_block') and c.kind not in ('part_of', 'replies_to')) c;
  end if;
  perform public.backlink_mark_links(kinds, ids);
  return null;
end $$;

-- comment_blocks: each block that came to hold a position or lost it, by comment_id, block_id and
-- whether position is null.
create function public.backlink_mark_comment_blocks() returns trigger language plpgsql as $$
declare
  keys text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(distinct c.comment_id::text || '/' || c.block_id) into keys
    from (
      select r.comment_id, r.block_id from new_rows r where r.position is not null
    ) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(distinct c.comment_id::text || '/' || c.block_id) into keys
    from (
      select r.comment_id, r.block_id from old_rows r where r.position is not null
    ) c;
  else
    select pg_catalog.array_agg(distinct c.comment_id::text || '/' || c.block_id) into keys
    from (
      (select r.comment_id, r.block_id from old_rows r where r.position is not null except all select r.comment_id, r.block_id from new_rows r where r.position is not null)
      union all
      (select r.comment_id, r.block_id from new_rows r where r.position is not null except all select r.comment_id, r.block_id from old_rows r where r.position is not null)
    ) c;
  end if;
  perform public.backlink_mark_pending('comment_block_row', keys);
  return null;
end $$;

-- message_blocks: each block that came to hold a position or lost it, by message_id, block_id and
-- whether position is null.
create function public.backlink_mark_message_blocks() returns trigger language plpgsql as $$
declare
  keys text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(distinct c.message_id::text || '/' || c.block_id) into keys
    from (
      select r.message_id, r.block_id from new_rows r where r.position is not null
    ) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(distinct c.message_id::text || '/' || c.block_id) into keys
    from (
      select r.message_id, r.block_id from old_rows r where r.position is not null
    ) c;
  else
    select pg_catalog.array_agg(distinct c.message_id::text || '/' || c.block_id) into keys
    from (
      (select r.message_id, r.block_id from old_rows r where r.position is not null except all select r.message_id, r.block_id from new_rows r where r.position is not null)
      union all
      (select r.message_id, r.block_id from new_rows r where r.position is not null except all select r.message_id, r.block_id from old_rows r where r.position is not null)
    ) c;
  end if;
  perform public.backlink_mark_pending('message_block_row', keys);
  return null;
end $$;

-- ask_blocks: the ask whose current parts changed, and each block that came to hold a position or
-- lost it, by ask_id, block_id, node_id and whether position is null. It refuses a row whose node
-- id is not `ask/<ask id>#<block id>`, as refs' item block index writes it, so a link to a part
-- marks the part's ask from the link's own row (backlink_ask_of_part) even where the part's row
-- commits at the same moment and backlink_mark_links' read of ask_blocks misses it. A CHECK
-- constraint would refuse the same rows, but adding one takes ACCESS EXCLUSIVE on ask_blocks,
-- which long reads hold. A row written before this migration is judged at its next update.
create function public.backlink_mark_ask_blocks() returns trigger language plpgsql as $$
declare
  asks text[];
  keys text[];
begin
  -- A delete has no new_rows, and PL/pgSQL plans an if's whole condition as one query, so the
  -- read of new_rows sits in an if of its own.
  if tg_op <> 'DELETE' then
    if exists (select 1 from new_rows r where r.node_id <> 'ask/' || r.ask_id::text || '#' || r.block_id) then
      raise exception 'an ask_blocks row''s node_id is not ask/<ask_id>#<block_id>' using errcode = 'check_violation';
    end if;
  end if;
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(distinct c.ask_id::text), pg_catalog.array_agg(distinct c.ask_id::text || '/' || c.block_id) into asks, keys
    from (
      select r.ask_id, r.block_id, r.node_id from new_rows r where r.position is not null
    ) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(distinct c.ask_id::text), pg_catalog.array_agg(distinct c.ask_id::text || '/' || c.block_id) into asks, keys
    from (
      select r.ask_id, r.block_id, r.node_id from old_rows r where r.position is not null
    ) c;
  else
    select pg_catalog.array_agg(distinct c.ask_id::text), pg_catalog.array_agg(distinct c.ask_id::text || '/' || c.block_id) into asks, keys
    from (
      (select r.ask_id, r.block_id, r.node_id from old_rows r where r.position is not null except all select r.ask_id, r.block_id, r.node_id from new_rows r where r.position is not null)
      union all
      (select r.ask_id, r.block_id, r.node_id from new_rows r where r.position is not null except all select r.ask_id, r.block_id, r.node_id from old_rows r where r.position is not null)
    ) c;
  end if;
  perform public.backlink_mark_links(pg_catalog.array_fill('ask'::text, array[coalesce(pg_catalog.cardinality(asks), 0)]), asks);
  perform public.backlink_mark_pending('ask_block_row', keys);
  return null;
end $$;

-- document_blocks: each row changed in node_id, type.
create function public.backlink_mark_document_blocks() returns trigger language plpgsql as $$
declare
  keys text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(distinct c.node_id) into keys
    from (
      select r.node_id, r.type from new_rows r
    ) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(distinct c.node_id) into keys
    from (
      select r.node_id, r.type from old_rows r
    ) c;
  else
    select pg_catalog.array_agg(distinct c.node_id) into keys
    from (
      (select r.node_id, r.type from old_rows r except all select r.node_id, r.type from new_rows r)
      union all
      (select r.node_id, r.type from new_rows r except all select r.node_id, r.type from old_rows r)
    ) c;
  end if;
  perform public.backlink_mark_pending('document_block', keys);
  return null;
end $$;

-- artifacts: each row changed in id, ref_key.
create function public.backlink_mark_artifacts() returns trigger language plpgsql as $$
declare
  keys text[];
begin
  if tg_op = 'INSERT' then
    select pg_catalog.array_agg(distinct c.id::text) into keys
    from (
      select r.id, r.ref_key from new_rows r
    ) c;
  elsif tg_op = 'DELETE' then
    select pg_catalog.array_agg(distinct c.id::text) into keys
    from (
      select r.id, r.ref_key from old_rows r
    ) c;
  else
    select pg_catalog.array_agg(distinct c.id::text) into keys
    from (
      (select r.id, r.ref_key from old_rows r except all select r.id, r.ref_key from new_rows r)
      union all
      (select r.id, r.ref_key from new_rows r except all select r.id, r.ref_key from old_rows r)
    ) c;
  end if;
  perform public.backlink_mark_pending('artifact', keys);
  return null;
end $$;

-- graph_nodes, for each row its triggers' WHEN lets through: a node another transaction may link
-- to, so the worker finds what links to it after the commit, and an attribute node, whose targets
-- block_pointer_targets reads, which marks everything.
create function public.backlink_mark_graph_nodes() returns trigger language plpgsql as $$
declare
  keys text[] := array[]::text[];
begin
  if tg_op <> 'INSERT' then
    keys := keys || (old.kind || ':' || old.id);
  end if;
  if tg_op <> 'DELETE' then
    keys := keys || (new.kind || ':' || new.id);
  end if;
  if (tg_op <> 'INSERT' and old.kind = 'attribute') or (tg_op <> 'DELETE' and new.kind = 'attribute') then
    perform public.backlink_mark_pending('everything', array['']);
  else
    perform public.backlink_mark_pending('graph_node', keys);
  end if;
  return null;
end $$;

-- graph_tuples, for each row its triggers' WHEN lets through: a tuple of a kind the count reads to
-- an ask or a part of one, and an attribute_of tuple, which block_pointer_targets reads, which
-- marks everything.
create function public.backlink_mark_graph_tuples() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then
    if old.kind = 'attribute_of' and old.to_kind = 'supertag' then
      perform public.backlink_mark_pending('everything', array['']);
    end if;
    if old.to_kind in ('ask', 'ask_block') and old.kind not in ('in_document', 'part_of', 'replies_to') then
      perform public.backlink_mark_links(array[old.to_kind], array[old.to_id]);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.kind = 'attribute_of' and new.to_kind = 'supertag' then
      perform public.backlink_mark_pending('everything', array['']);
    end if;
    if new.to_kind in ('ask', 'ask_block') and new.kind not in ('in_document', 'part_of', 'replies_to') then
      perform public.backlink_mark_links(array[new.to_kind], array[new.to_id]);
    end if;
  end if;
  return null;
end $$;
