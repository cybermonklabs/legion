\pset pager off
\pset footer off
\pset tuples_only on
\pset format unaligned
\set here :DBNAME
\c z_fill_a
select 'the memory of the server emptied', buffers_evicted from z_places.pg_buffercache_evict_all();
\c :here
set jit = off;
select 'FIRST RUN, all from disk';
explain (analyze, buffers) select distinct c.id from public.search_text_versions c where c.kind = 'comment' and exists (select from public.search_text_versions m where m.kind = 'message' and m.id = c.id);
select 'SECOND RUN';
explain (analyze, buffers) select distinct c.id from public.search_text_versions c where c.kind = 'comment' and exists (select from public.search_text_versions m where m.kind = 'message' and m.id = c.id);
select 'ROWS', kind, count(*), count(distinct id) from public.search_text_versions group by kind order by kind;
select 'PAGES', relname, relpages, 'all visible', relallvisible, pg_size_pretty(pg_relation_size(oid)) from pg_class where oid in ('public.search_text_versions'::regclass, 'public.search_text_versions_pkey'::regclass);
