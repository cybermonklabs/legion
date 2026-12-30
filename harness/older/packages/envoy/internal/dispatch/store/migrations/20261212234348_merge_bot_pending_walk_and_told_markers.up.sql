-- Persist each repository's bounded pending-half walk and acknowledgement state
-- for departure and whole-unit notices. mergebotstore.Store.NextHalf uses
-- Store.readHalfCursor and Store.saveHalfCursor to resume the walk across steps.
-- Store.UntoldLeft reads partial indexes of untold departures and member numbers.
-- mergebotstore.InsertTellTx inserts receipts in merge_bot_tells. The
-- merge_bot_mark_notice_told trigger updates told_at and told_members in that
-- transaction, including receipts from older writers and notices without issues.
-- Rollout: add nullable cursor/told columns and a defaulted member array, then
-- backfill markers from existing receipts. Apply before readers use the markers.
-- The trigger keeps earlier receipt writers compatible. Production stays
-- off/print until cutover approval.
alter table merge_bot_staging_claims
    add column half_cursor_at timestamptz,
    add column half_cursor_id uuid,
    -- mergebot.splitStaging creates at most two halves; zero denotes no cursor.
    -- squawk-ignore prefer-bigint-over-int
    add column half_cursor_ordinal integer;
alter table merge_bot_staging_left add column told_at timestamptz;
-- These are GitHub PullRequest.number values, signed 32-bit GraphQL Ints.
-- https://docs.github.com/en/graphql/reference/other#int
-- squawk-ignore prefer-bigint-over-int
alter table merge_bot_stagings add column told_members integer[] not null default '{}';

update merge_bot_staging_left l set told_at=t.told_at from merge_bot_tells t
where t.repo=l.repo and t.staging=l.staging and t.number=l.number and t.head=l.head;
update merge_bot_stagings s set told_members=array(
    select distinct t.number from merge_bot_tells t
    where t.repo=s.repo and t.staging=s.id and exists(
        select 1 from jsonb_array_elements(s.members) m where (m->>'number')::int=t.number and m->>'head'=t.head)
) where s.verdict in ('unknown','stalled');

create function merge_bot_mark_notice_told() returns trigger language plpgsql as $$
begin
    update merge_bot_staging_left set told_at=new.told_at
    where repo=new.repo and staging=new.staging and number=new.number and head=new.head and told_at is null;
    update merge_bot_stagings s set told_members=array_append(s.told_members,new.number)
    where s.repo=new.repo and s.id=new.staging and s.verdict in ('unknown','stalled')
      and not new.number=any(s.told_members)
      and exists(select 1 from jsonb_array_elements(s.members) m where (m->>'number')::int=new.number and m->>'head'=new.head);
    return new;
end
$$;
create trigger merge_bot_notice_told after insert on merge_bot_tells
for each row execute function merge_bot_mark_notice_told();

-- This release creates the departure table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_staging_left_untold on merge_bot_staging_left(repo,staging,number)
where told_at is null;
-- This release creates the staging table; no released binary writes it.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_untold_members on merge_bot_stagings(repo,id)
where verdict in ('unknown','stalled') and cardinality(told_members)<
    case when jsonb_typeof(members)='array' then jsonb_array_length(members) else 0 end;
