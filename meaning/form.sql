\pset tuples_only on
\pset format unaligned
\pset fieldsep ' '
select 'FORM', count(*), 'parts:', count(*) filter (where v.attstorage = 'p'), 'with the vector in the row,', count(*) filter (where c.reloptions::text ~ 'toast_tuple_target=4080'), 'with the target 4080,', count(*) filter (where p.attstorage = 'e'), 'with the prefix to go outside' from pg_inherits i join pg_class c on c.oid = i.inhrelid join pg_attribute v on v.attrelid = c.oid and v.attname = 'embedding' join pg_attribute p on p.attrelid = c.oid and p.attname = 'embedding_prefix' where i.inhparent = 'public.meaning_vectors'::regclass;
