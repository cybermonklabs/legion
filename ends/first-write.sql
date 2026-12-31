-- first-write.sql: the state around the first write of the ends. Run it before the server of step b starts, and again once its log
-- says "dispatch: the keyword fill wrote the ends of the versions stored before them". The differences are what the write cost.
\pset pager off
select clock_timestamp() as at, pg_current_wal_lsn() as wal,
       (select ends_written from public.search_text_versions_fill where id = 1) as ends_written,
       count(*) as versions, count(*) filter (where ended_at <> 'infinity') as ended,
       pg_relation_size('public.search_text_versions') as heap_bytes, pg_table_size('public.search_text_versions') as heap_and_text_bytes
  from public.search_text_versions;
select indexrelname, pg_relation_size(indexrelid) as bytes from pg_stat_user_indexes where relid = 'public.search_text_versions'::regclass order by 1;
select n_tup_upd, n_tup_hot_upd, n_dead_tup, last_autovacuum from pg_stat_user_tables where relid = 'public.search_text_versions'::regclass;
-- Must be 0 once ends_written is true: rows whose end is not the earliest start among the later versions of their item.
with right_ends as (
  select kind, id, event_seq, ended_at,
         coalesce(min(started_at) over (partition by kind, id order by event_seq rows between 1 following and unbounded following), 'infinity') as want
    from public.search_text_versions)
select count(*) as wrong_ends from right_ends where ended_at <> want;
