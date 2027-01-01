-- No graph, and the fill from its first row, as on a database that it has never touched: what the triggers copied before goes, so that time and sizes are those of one fill.
do $$
declare g text;
begin
  for g in select format('%I.%I', n.nspname, x.relname) from pg_index i join pg_class x on x.oid = i.indexrelid join pg_namespace n on n.oid = x.relnamespace join pg_am a on a.oid = x.relam where a.amname = 'hnsw' and i.indrelid in (select inhrelid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass) loop execute 'drop index ' || g; end loop;
end $$;
truncate public.meaning_vectors;
update public.meaning_vectors_fill set kind = '', id = '', done = false, backup_ref = 'the tester''s copy, thrown away afterwards', paused = false where singleton;
