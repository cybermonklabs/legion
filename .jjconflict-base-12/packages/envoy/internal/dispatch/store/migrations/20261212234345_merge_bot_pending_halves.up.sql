-- Retain the ordinals of consumed split halves so completed child stagings do not
-- cause the same half to run again. mergebotstore.Store.NextHalf reads the parent
-- array through the pending-halves index. Store.ConsumeStagingHalf retires empty
-- matching halves. Store.StartStaging calls consumeStartedHalfTx to consume a half
-- in the same transaction that inserts its child.
-- The half-children index serves the backfill's lookup of existing child rows.
-- Rollout: add a defaulted column that keeps older inserts valid, then backfill
-- consumption already proved by children. Apply before consumption readers and
-- writers run. Production stays off/print until cutover approval.
-- mergebot.splitStaging creates at most two halves, so these ordinals are 1 or 2.
-- squawk-ignore prefer-bigint-over-int
alter table merge_bot_stagings add column consumed_halves integer[] not null default '{}';

-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_half_children on merge_bot_stagings(repo,half_of) where half_of is not null;

-- Retain the consumption already proved by children written before this column.
update merge_bot_stagings s set consumed_halves=array(
    select h.ordinality::int
    from jsonb_array_elements(case when jsonb_typeof(s.halves)='array' then s.halves else '[]'::jsonb end) with ordinality h(members,ordinality)
    where exists(select 1 from merge_bot_stagings child where child.repo=s.repo and child.half_of=s.id
        and jsonb_path_query_array(child.members,'$[*].number') <@ h.members)
) where s.verdict='splits';

-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_pending_halves on merge_bot_stagings(repo,ended_at,id)
where ended_at is not null and verdict='splits'
    and cardinality(consumed_halves)<case when jsonb_typeof(halves)='array' then jsonb_array_length(halves) else 0 end;
