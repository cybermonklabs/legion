-- insert-cost.sql: what one insert that replaces a version costs, and how much of it is the trigger search_text_versions_inserted.
-- Run with psql on a copy that has step b's migration. It writes nothing that stays: each insert is rolled back.
-- For each kind: the item with the most versions, and one with the median number. Each insert runs five times.
\pset pager off
\timing off
create temporary table insert_cost_items as
  with counted as (
    select kind, id, count(*) as versions,
           row_number() over (partition by kind order by count(*) desc, id) as most,
           row_number() over (partition by kind order by count(*), id) as least,
           count(*) over (partition by kind) as items
      from public.search_text_versions group by kind, id
  )
  select kind, id, versions, case when most = 1 then 'most' else 'median' end as which
    from counted where most = 1 or least = (items + 1) / 2;
select * from insert_cost_items order by kind, which;
select format($q$\echo == %s %s, %s versions, run %s
begin;
explain (analyze, buffers, wal, costs off)
insert into public.search_text_versions
select (jsonb_populate_record(v, jsonb_build_object('event_seq', v.event_seq + 1, 'started_at', clock_timestamp(), 'ended_at', 'infinity'))).*
  from public.search_text_versions v where v.kind = %L and v.id = %L order by v.event_seq desc limit 1;
rollback;$q$, kind, which, versions, run, kind, id)
  from insert_cost_items cross join generate_series(1, 5) run order by kind, which, run
\g (tuples_only=on format=unaligned) :out
\i :out
