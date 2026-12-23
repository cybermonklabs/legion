-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:008760f3210a3d83ede58b81ad9a017d3b611aec7bca45d179ffec3a849d3542
-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:96bd7950a614170d402333e4675bda8c935ad75379b5ebf56178d227bca552c2
-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:d9f2667056d1197db578dfdaa8537e01f30203dae89f3cd4b8acc7533a7bb3cd
-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:bbafa1aac77bb32d1300c1b24f7d20fa25292c28a1e46bc935e24839f51ce9cf
--
-- 20261203101733_priority_members_tuples.up.sql — the deferred constraint trigger on
-- `priority_tuples` that keeps 20261203101732's `priority_members` equal to its `advances` facts.
--
-- After insert of an `advances` fact (`from_kind = 'issue'`, `kind = 'advances'`,
-- `to_kind = 'priority'`), it recomputes that priority for the stating issue's subtree through
-- `priority_members_recompute` (the table's one writer at this release), at the commit of the
-- writer's transaction and under the advisory lock every writer of the table takes
-- (20261203101732 says why it is deferred and locked).
--
-- Locks: every statement here is a `set`, `create function` or `create trigger`;
-- no existing row is read or rewritten.
-- `create constraint trigger` takes SHARE ROW EXCLUSIVE on `priority_tuples` (waits for writers
-- only, never for readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this
-- migration locks no other existing table. It is a migration of its own, apart from the trigger on
-- `issues`, because a priority write locks `priority_tuples` then `issues` and an issue write
-- `issues` then `priority_tuples`: one transaction that took the lock of both tables would hold
-- one while it waited for the other, behind a writer that waits on it. Between the two migrations
-- a write of `priority_tuples` fires no trigger, so the fill (20261203101734) waits for every
-- transaction older than its progress row, which this migration's commit precedes.
--
-- Membership model, read cutover, census comparison and rollback:
-- 20261203101732_priority_members.up.sql. Fill operation:
-- 20261203101734_priority_members_fill.up.sql.

set local lock_timeout = '500ms';

create or replace function priority_tuples_priority_members_recompute() returns trigger language plpgsql as $$
begin
  perform public.priority_members_recompute(array[new.from_id], new.to_id, true);
  return null;
end $$;

create constraint trigger priority_tuples_priority_members
  after insert on priority_tuples
  deferrable initially deferred
  for each row
  when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function priority_tuples_priority_members_recompute();
