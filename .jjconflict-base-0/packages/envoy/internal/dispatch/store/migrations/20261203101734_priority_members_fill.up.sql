-- 20261203101734_priority_members_fill.up.sql — the single progress row for the batched boot fill
-- of `priority_members` (store.FillPriorityMembers).
--
-- Migration 20261203101732 created `priority_members` and its deferred constraint triggers on
-- `issues`, and 20261203101733 its trigger on `priority_tuples`, filling nothing. Every write that
-- started after both committed fires those triggers; rows written before them, and writes from
-- transactions that started before them, are filled once by `store.FillPriorityMembers`.
--
-- Why this progress table is its own migration after 20261203101732 and 20261203101733:
--   1. Transaction ordering: `migration_xid` records `pg_current_xact_id()` of this migration,
--      which runs in a transaction strictly after both committed. Every write that could have
--      missed a trigger took its transaction id before that trigger's migration committed and
--      therefore strictly before `migration_xid`. Waiting until
--      `pg_snapshot_xmin(pg_current_snapshot()) > migration_xid` before filling guarantees every
--      such transaction has ended before the first fill batch reads any row. In the trigger's own
--      migration, a concurrent writer could acquire an xid after the migration's own xid and before
--      its commit, miss the trigger, and not be waited for.
--   2. Pre-deploy census exemption: keeping the `insert` of this singleton row out of the two
--      trigger migrations leaves them made purely of catalog-only statements (`set`,
--      `create table`, `create index`, `create function`, `create trigger`), so the census exempts
--      their locks on `issues` and `priority_tuples` from `pgmigrate.CensusTableLimit`. This
--      migration touches only the new table `priority_members_fill` and locks no existing table.
--
-- `cursor` is the last `issues.key` the fill processed in keyset order (empty before the first
-- batch). `done` stays false until the last batch commits; reads keep the recursive walk until
-- `done` reads true.
create table priority_members_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into priority_members_fill (migration_xid) values (pg_current_xact_id());
