-- 20261221081302_text_trees_partitioned.up.sql
--
-- The last of three migrations that partition text_trees by display-tree version
-- (dispatch://INFRA-9244): text_trees becomes a parent partitioned by range of version, with no rows
-- of its own, and the table as it stood becomes its partition text_trees_legacy, for every version
-- below H, the bound text_trees_legacy_versions holds (20261221081300, validated by 20261221081301).
-- Each later version gets a partition of its own, text_trees_v<N> for N to N+1, which the first
-- process at that version makes (store.EnsureTextTreePartition), and retention retires a version by
-- detaching its partition concurrently and dropping it, which reads none of its rows
-- (store.DropTextTreePartitionsBelow). No default partition: it would make every later ATTACH scan
-- it, and DETACH ... CONCURRENTLY refuses a table that has one.
--
-- The parent keeps an index on version, text_trees_by_version, made here on the empty parent; every
-- partition gets its copy, and ATTACH adopts the legacy table's own text_trees_version for it,
-- building nothing. The release before reads max(version) through the parent in its retention's
-- bound, which without it would read each version partition's whole heap.
--
-- ATTACH reads no row: a validated `check (version < H)` on a NOT NULL column implies the bound
-- `from (minvalue) to (H)`. The 2 s statement_timeout ends the migration rather than let a scan run
-- under ACCESS EXCLUSIVE if that ever stopped holding.
--
-- Locks: before the file's statements the runner takes SHARE UPDATE EXCLUSIVE on text_trees (its
-- first lock), which cancels a routine autovacuum of the table. The renames take ACCESS EXCLUSIVE on
-- the old table, held to the end of the transaction; they wait for statements already running on
-- text_trees and hold back new ones while they wait, at most the file's 1 s lock_timeout, and the
-- runner then tries again within its three-minute budget. ATTACH takes SHARE UPDATE EXCLUSIVE on the
-- new parent.
--
-- The release before this one keeps serving: it names only text_trees and its columns, which the
-- parent keeps with the same key. Postgres plans its prepared statements again against the parent,
-- and its stores at its own version route to the legacy partition. Rollback: an image rollback alone
-- while a partition covers the rolled-back release's version (on production, the legacy partition);
-- a revert of this change ships one forward migration whose text is the three partitioning
-- migrations' .down.sql files in a rollback's order, this file's first, which takes text_trees back
-- whether retention has dropped the legacy partition or not and leaves the three migrations'
-- versions recorded, so a boot of this build after the revert refuses to start rather than partition
-- the table again; this file's .down.sql header gives the order and the by-hand recovery command,
-- which deletes them.
--
-- On a copy of production's table (136 GB of TOAST) under a load of reads and stores, the three
-- migrations took 0.15 s, 2.31 s and 0.20 s, and the longest store in flight 25.4 ms, 38.8 ms and
-- 24.8 ms.
--
-- A rollback to a build of this change whose version's partition a newer build's retention left
-- detach-pending is repaired off the request path: the boot's ensure, which tries again for a
-- minute after a lock timeout or while another process holds the partition key for its own
-- repair, or else the display tree fill's ensure before its first store, finishes the detach with
-- FINALIZE and attaches the same table again with its rows. A store on the request path never runs
-- FINALIZE, which waits for every older snapshot: until the repair it returns at once with an error
-- naming the partition, and its read answers from the markdown.
--
-- The release before this one still deletes by ctid in its retention, and on a partitioned table a
-- ctid names one row in each partition, so its delete also removes the rows of other partitions
-- that share the ctids it deletes: it loses only cached trees, which readers store again, and on
-- production only after a raise, since until then the legacy partition is its only partition.
--
-- No display-tree version may be raised in a release before this one is live (the raise would put
-- two versions in the legacy partition, and the release before would delete the older one row by
-- row during this release's roll); it may ship with it.
set local lock_timeout = '1s';
set local statement_timeout = '2s';
create table public.text_trees_partitioned (
    sum bytea not null,
    -- ATTACH needs the parent's columns to match the legacy table's types exactly.
    -- squawk-ignore prefer-bigint-over-smallint
    mode smallint not null,
    -- ATTACH needs the parent's columns to match the legacy table's types exactly.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    tree bytea not null,
    created_at timestamptz not null default now(),
    primary key (sum, mode, version)
) partition by range (version);
create index text_trees_by_version on public.text_trees_partitioned (version);
-- The old name now names the partitioned parent, with the same columns and key, so both builds
-- keep reading and writing it.
-- squawk-ignore renaming-table
alter table public.text_trees rename to text_trees_legacy;
-- squawk-ignore renaming-object
alter index public.text_trees_pkey rename to text_trees_legacy_pkey;
-- squawk-ignore renaming-table
alter table public.text_trees_partitioned rename to text_trees;
-- squawk-ignore renaming-object
alter index public.text_trees_partitioned_pkey rename to text_trees_pkey;
do $$
declare h integer;
begin
  select (regexp_match(pg_get_constraintdef(c.oid), 'version < (\d+)'))[1]::integer into h
    from pg_constraint c
   where c.conrelid = 'public.text_trees_legacy'::regclass and c.conname = 'text_trees_legacy_versions' and c.convalidated;
  if h is null then raise exception 'text_trees_legacy_versions is missing or not validated'; end if;
  execute format('alter table public.text_trees attach partition public.text_trees_legacy for values from (minvalue) to (%s)', h);
end $$;
