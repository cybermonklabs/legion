-- form-c.sql: makes the forms C and F in a full copy of the database (z_fill_a or z_fill_b; what stood in meaning_vectors goes).
-- psql -X -v ON_ERROR_STOP=1 -f form-c.sql, as a superuser. It writes all of meaning_vectors again, as the program's fill does,
-- the three small kinds first, and then a table of the full vectors of those kinds.
\set ON_ERROR_STOP on
\timing on
set client_min_messages = warning;
do $$
declare t text;
begin
  for t in select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.oid in (select inhrelid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass) loop
    execute format('alter table %s reset (toast_tuple_target)', t);
  end loop;
end $$;
truncate public.meaning_vectors;
alter table public.meaning_vectors drop column if exists item_vector;
alter table public.meaning_vectors
  alter column embedding set storage external, alter column embedding_prefix set storage external,
  -- Without this the vector in the row pushes the short texts out of it: PostgreSQL moves each value of more than 24 bytes out until
  -- the row has 2 kB or none is left. A higher toast_tuple_target is no way: documents and comments would keep their vectors in the row.
  alter column project_key set storage main, alter column kind set storage main, alter column id set storage main,
  alter column owner_id set storage main, alter column author_kind set storage main, alter column model set storage main,
  add column item_vector public.halfvec(1536) storage plain generated always as (
    case when kind in ('issue', 'ask_part', 'message_block') then embedding end) stored;
do $$
declare
  v_old constant text := pg_get_functiondef('public.meaning_vectors_fill_batch(integer)'::regprocedure);
  v_new constant text := regexp_replace(v_old, 'v_order constant text\[\] := array\[[^]]*\]', 'v_order constant text[] := array[''ask_part'', ''issue'', ''message_block'', ''comment_block'', ''document_block'']');
begin
  if v_new !~ 'message_block'', ''comment_block' then raise exception 'the order of the kinds is not where it was'; end if;
  execute v_new;
end $$;
update public.meaning_vectors_fill set kind = '', id = '', done = false, paused = false, backup_ref = 'the tester''s copy, thrown away afterwards' where singleton;
do $$
declare d boolean := false; p boolean; n bigint := 0; w bigint;
begin
  while not d loop
    select b.done, b.paused, b.written into d, p, w from public.meaning_vectors_fill_batch(200) b;
    if p and not d then raise exception 'the fill is paused'; end if;
    n := n + w; commit;
  end loop;
  raise warning 'the fill wrote % rows', n;
end $$;
vacuum (analyze) public.meaning_vectors;
create schema if not exists z_near;
drop table if exists z_near.item_full;
create table z_near.item_full (project_key text, kind text not null, id text not null, model text not null, embedding public.vector(1536) not null);
alter table z_near.item_full alter column project_key set storage main, alter column kind set storage main, alter column id set storage main, alter column model set storage main, alter column embedding set storage plain;
insert into z_near.item_full select project_key, kind, id, model, embedding from public.embeddings where kind in ('issue', 'ask_part', 'message_block') and embedding is not null and model is not null order by kind, id;
alter table z_near.item_full add primary key (kind, id);
vacuum (analyze) z_near.item_full;
