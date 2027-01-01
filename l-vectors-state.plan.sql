-- l-vectors-state: how much of meaning_vectors and of its graphs the copy already holds. Reads only.
/*
beside nothing: it only reads
*/
\pset pager off
\pset tuples_only on
\pset format unaligned
select 'parts', c.relkind, count(*), pg_size_pretty(sum(pg_relation_size(c.oid))), pg_size_pretty(sum(pg_table_size(c.oid))), sum(greatest(c.reltuples, 0))::bigint from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and c.relname ~ '^meaning_vectors' group by c.relkind order by 1, 2;
select 'rows', (select count(*) from public.meaning_vectors), 'embeddings', (select count(*) from public.embeddings where embedding is not null);
select 'graphs', am.amname, count(*), count(*) filter (where not i.indisvalid), pg_size_pretty(sum(pg_relation_size(i.indexrelid))) from pg_index i join pg_class t on t.oid = i.indrelid join pg_class x on x.oid = i.indexrelid join pg_am am on am.oid = x.relam where t.relname ~ '^(meaning_vectors|embeddings)' group by am.amname, t.relname ~ '^embeddings' order by 2;
select 'biggest', c.relname, pg_size_pretty(pg_table_size(c.oid)), c.reltuples::bigint from pg_class c where c.relname ~ '^meaning_vectors' and c.relkind = 'r' order by pg_table_size(c.oid) desc limit 8;
select 'state', c.relname, c.reltuples::bigint from pg_class c join pg_namespace n on n.oid = c.relnamespace where n.nspname = 'public' and c.relkind = 'r' and c.relname ~ 'meaning|vectors' and c.relname !~ '^meaning_vectors_p' order by 2 limit 30;
