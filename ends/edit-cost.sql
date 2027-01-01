-- edit-cost.sql: what one normal edit costs ever after, with the trigger search_text_versions_inserted and without it. Each edit is a
-- transaction of its own that adds a next version to one comment or issue. 500 edits with it, 500 without, and both once more.
-- words_index is the log that the word index wrote (pg_walinspect, resource manager Gin, page images left out). It shows what the
-- index gains also where vacuum left free room, so that no file grows. The database must have no other writer meanwhile.
-- IT WRITES ROWS THAT STAY: run it on a copy that is thrown away, after every other measurement.
\pset pager off
\set QUIET on
create extension if not exists pg_walinspect;
select setseed(0.5) \g /dev/null
create temporary table edit_cost_items as
  select kind, id, event_seq, row_number() over (order by random()) as place
    from (select kind, id, max(event_seq) as event_seq from public.search_text_versions where kind in ('issue', 'comment') group by kind, id) i;
create temporary table edit_cost_marks (place serial, what text, at timestamptz, wal pg_lsn, words_file bigint, updated bigint, hot bigint);
create function pg_temp.edit_cost_mark(said text) returns void language sql as $$
  insert into edit_cost_marks (what, at, wal, words_file, updated, hot)
  select said, clock_timestamp(), pg_current_wal_insert_lsn(), pg_relation_size('public.search_text_versions_search'), n_tup_upd, n_tup_hot_upd
    from pg_stat_user_tables where relid = 'public.search_text_versions'::regclass
$$;
\set edits 'select format(\'insert into public.search_text_versions select (jsonb_populate_record(v, jsonb_build_object(%L, v.event_seq + 1, %L, clock_timestamp(), %L, %L))).* from public.search_text_versions v where v.kind = %L and v.id = %L and v.event_seq = %s\', \'event_seq\', \'started_at\', \'ended_at\', \'infinity\', kind, id, event_seq) from edit_cost_items where place > :after and place <= :after + 500 order by place'
select pg_stat_force_next_flush() \g /dev/null
select pg_temp.edit_cost_mark('start') \g /dev/null
\set after 0
:edits \gexec
select pg_stat_force_next_flush() \g /dev/null
select pg_temp.edit_cost_mark('with the trigger') \g /dev/null
alter table public.search_text_versions disable trigger search_text_versions_inserted;
\set after 500
:edits \gexec
select pg_stat_force_next_flush() \g /dev/null
select pg_temp.edit_cost_mark('without it') \g /dev/null
alter table public.search_text_versions enable trigger search_text_versions_inserted;
\set after 1000
:edits \gexec
select pg_stat_force_next_flush() \g /dev/null
select pg_temp.edit_cost_mark('with the trigger') \g /dev/null
alter table public.search_text_versions disable trigger search_text_versions_inserted;
\set after 1500
:edits \gexec
select pg_stat_force_next_flush() \g /dev/null
select pg_temp.edit_cost_mark('without it') \g /dev/null
alter table public.search_text_versions enable trigger search_text_versions_inserted;
select m.what as "500 edits", round((extract(epoch from m.at - m.began) * 1000 / 500)::numeric, 2) as ms_an_edit,
       (select round(sum(record_size) / 500) from pg_get_wal_stats(m.from_wal, m.wal, false) where "resource_manager/record_type" = 'Gin') as words_index_bytes_an_edit,
       (select round(sum(record_size) / 500) from pg_get_wal_stats(m.from_wal, m.wal, false)) as log_bytes_an_edit,
       (select sum(count) from pg_get_wal_stats(m.from_wal, m.wal, false) where "resource_manager/record_type" = 'Gin') as words_index_records,
       m.words_file - m.words_before as words_file_grew, m.updated - m.updated_before as updated, m.hot - m.hot_before as hot
  from (select *, lag(at) over w as began, lag(wal) over w as from_wal, lag(words_file) over w as words_before, lag(updated) over w as updated_before, lag(hot) over w as hot_before
          from edit_cost_marks window w as (order by place)) m where m.place > 1 order by m.place;
