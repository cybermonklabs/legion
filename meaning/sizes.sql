\pset tuples_only on
\pset format unaligned
\pset fieldsep ' '
with p as (select c.oid, c.reltoastrelid, c.relname, c.reltuples from pg_inherits i join pg_class c on c.oid = i.inhrelid where i.inhparent = 'public.meaning_vectors'::regclass)
select 'SIZE meaning_vectors: parts', count(*), 'rows', sum(greatest(reltuples, 0))::bigint, 'table MB', (sum(pg_relation_size(oid)) / 1048576)::bigint, 'outside the rows MB', (sum(pg_relation_size(reltoastrelid)) / 1048576)::bigint, 'its indexes MB', (sum(pg_indexes_size(oid)) / 1048576)::bigint, 'graphs', (select count(*) from pg_index i join pg_class x on x.oid = i.indexrelid join pg_am a on a.oid = x.relam where a.amname = 'hnsw' and i.indrelid in (select oid from p)) from p;
select 'SIZE embeddings: rows', c.reltuples::bigint, 'table MB', pg_relation_size(c.oid) >> 20, 'outside the rows MB', pg_relation_size(c.reltoastrelid) >> 20, 'its indexes MB', pg_indexes_size(c.oid) >> 20 from pg_class c where c.oid = 'public.embeddings'::regclass;
select 'PART', c.relname, 'rows', c.reltuples::bigint, 'table MB', pg_relation_size(c.oid) >> 20, 'outside MB', pg_relation_size(c.reltoastrelid) >> 20 from pg_inherits i join pg_class c on c.oid = i.inhrelid where i.inhparent = 'public.meaning_vectors'::regclass order by pg_table_size(c.oid) desc limit 6;
