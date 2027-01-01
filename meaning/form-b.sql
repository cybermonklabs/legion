-- The vector in the row and its prefix outside. 8160 would leave the prefix in the row too, and without a target the ids would go outside.
do $$
declare t text;
begin
  for t in select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.oid = 'public.meaning_vectors'::regclass or c.oid in (select inhrelid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass) loop
    execute format('alter table only %s alter column embedding set storage plain, alter column embedding_prefix set storage external', t);
    if t <> 'public.meaning_vectors' then execute format('alter table %s set (toast_tuple_target = 4080)', t); end if;
  end loop;
end $$;
