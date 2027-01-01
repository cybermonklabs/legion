\pset tuples_only on
\pset format unaligned
\pset fieldsep ' '
select 'FEW', count(*), 'rows: outside the row stand', count(pg_column_toast_chunk_id(embedding)), 'vectors,', count(pg_column_toast_chunk_id(embedding_prefix)), 'prefixes,', count(pg_column_toast_chunk_id(id)) + count(pg_column_toast_chunk_id(owner_id)), 'ids' from (select * from public.meaning_vectors limit 2000) x;
