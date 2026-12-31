/*
beside the joined build, on its database: what a write of public.embeddings costs with the triggers that keep the rounded copy, and without them.
Every write is rolled back, and so is the change of the triggers.
*/
\pset pager off
\c
begin read write;
create temporary table picked as
  with one as (select kind, id, row_number() over (partition by kind order by md5(id)) as n from public.embeddings where kind in ('issue', 'ask_part', 'message_block') and embedding is not null),
  many as (select kind, min(id) as id, count(*) as texts, row_number() over (partition by kind order by count(*) desc, min(id)) as n from public.embeddings where kind in ('ask_part', 'message_block') and embedding is not null group by kind, split_part(id, '#', 1))
  select w.what, kind, id, 1::bigint as texts from one cross join (values ('insert, one text'), ('update, one text'), ('delete, one text')) w(what) where n <= 10
  union all select w.what, kind, id, texts from many cross join (values ('update, all texts of the largest items'), ('delete, all texts of the largest items')) w(what) where n <= 3;
create function pg_temp.cost(what text, k text, i text) returns text language plpgsql as $$
declare j json; t numeric; n bigint; own numeric; key text := split_part(i, '#', 1); one boolean := what !~ 'all texts';
begin
  begin
    if what ~ '^update' then
      execute 'explain (analyze, buffers, format json) update public.embeddings e set embedding = o.embedding, embedded_at = clock_timestamp() from (select embedding from public.embeddings where kind = $1 and id <> $2 and embedding is not null order by id limit 1) o where e.kind = $1 and e.id = any ($3)' into j
        using k, i, case when one then array[i] else array(select id from public.embeddings where kind = k and split_part(id, '#', 1) = key and embedding is not null) end;
    elsif what ~ '^insert' then
      execute 'explain (analyze, buffers, format json) insert into public.embeddings select (jsonb_populate_record(e, jsonb_build_object(''id'', e.id || ''7377''))).* from public.embeddings e where e.kind = $1 and e.id = $2' into j using k, i;
    else
      execute 'explain (analyze, buffers, format json) delete from public.embeddings where kind = $1 and id = any ($3)' into j
        using k, i, case when one then array[i] else array(select id from public.embeddings where kind = k and split_part(id, '#', 1) = key and embedding is not null) end;
    end if;
    select coalesce(sum((x->>'Time')::numeric), 0), coalesce(max((x->>'Calls')::numeric), 0) into own, n from json_array_elements(j->0->'Triggers') x where x->>'Trigger Name' ~ '^search_vectors_';
    raise exception using errcode = 'P7377', message = concat_ws(' ', j->0->>'Execution Time', own, n);
  exception when sqlstate 'P7377' then return sqlerrm; end;
end $$;
with ran as (select what, kind, texts, pg_temp.cost(what, kind, id) as got from picked cross join generate_series(1, 3) r)
select 'with' as triggers, what, kind, max(texts) as most_texts, count(*) as runs, round((percentile_cont(0.5) within group (order by split_part(got, ' ', 1)::numeric))::numeric, 2) as ms_median, round(max(split_part(got, ' ', 1)::numeric), 2) as ms_longest,
  round((percentile_cont(0.5) within group (order by split_part(got, ' ', 2)::numeric))::numeric, 2) as of_it_in_the_triggers, max(split_part(got, ' ', 3)::numeric) as calls from ran group by what, kind order by what, kind;
rollback;
\c
begin read write;
create temporary table picked as
  with one as (select kind, id, row_number() over (partition by kind order by md5(id)) as n from public.embeddings where kind in ('issue', 'ask_part', 'message_block') and embedding is not null),
  many as (select kind, min(id) as id, count(*) as texts, row_number() over (partition by kind order by count(*) desc, min(id)) as n from public.embeddings where kind in ('ask_part', 'message_block') and embedding is not null group by kind, split_part(id, '#', 1))
  select w.what, kind, id, 1::bigint as texts from one cross join (values ('insert, one text'), ('update, one text'), ('delete, one text')) w(what) where n <= 10
  union all select w.what, kind, id, texts from many cross join (values ('update, all texts of the largest items'), ('delete, all texts of the largest items')) w(what) where n <= 3;
alter table public.embeddings disable trigger search_vectors_insert, disable trigger search_vectors_update, disable trigger search_vectors_delete;
create function pg_temp.cost(what text, k text, i text) returns text language plpgsql as $$
declare j json; t numeric; n bigint; own numeric; key text := split_part(i, '#', 1); one boolean := what !~ 'all texts';
begin
  begin
    if what ~ '^update' then
      execute 'explain (analyze, buffers, format json) update public.embeddings e set embedding = o.embedding, embedded_at = clock_timestamp() from (select embedding from public.embeddings where kind = $1 and id <> $2 and embedding is not null order by id limit 1) o where e.kind = $1 and e.id = any ($3)' into j
        using k, i, case when one then array[i] else array(select id from public.embeddings where kind = k and split_part(id, '#', 1) = key and embedding is not null) end;
    elsif what ~ '^insert' then
      execute 'explain (analyze, buffers, format json) insert into public.embeddings select (jsonb_populate_record(e, jsonb_build_object(''id'', e.id || ''7377''))).* from public.embeddings e where e.kind = $1 and e.id = $2' into j using k, i;
    else
      execute 'explain (analyze, buffers, format json) delete from public.embeddings where kind = $1 and id = any ($3)' into j
        using k, i, case when one then array[i] else array(select id from public.embeddings where kind = k and split_part(id, '#', 1) = key and embedding is not null) end;
    end if;
    select coalesce(sum((x->>'Time')::numeric), 0), coalesce(max((x->>'Calls')::numeric), 0) into own, n from json_array_elements(j->0->'Triggers') x where x->>'Trigger Name' ~ '^search_vectors_';
    raise exception using errcode = 'P7377', message = concat_ws(' ', j->0->>'Execution Time', own, n);
  exception when sqlstate 'P7377' then return sqlerrm; end;
end $$;
with ran as (select what, kind, texts, pg_temp.cost(what, kind, id) as got from picked cross join generate_series(1, 3) r)
select 'without' as triggers, what, kind, max(texts) as most_texts, count(*) as runs, round((percentile_cont(0.5) within group (order by split_part(got, ' ', 1)::numeric))::numeric, 2) as ms_median, round(max(split_part(got, ' ', 1)::numeric), 2) as ms_longest,
  round((percentile_cont(0.5) within group (order by split_part(got, ' ', 2)::numeric))::numeric, 2) as of_it_in_the_triggers, max(split_part(got, ' ', 3)::numeric) as calls from ran group by what, kind order by what, kind;
rollback;
\c
begin read write;
create temporary table picked as
  with one as (select kind, id, row_number() over (partition by kind order by md5(id)) as n from public.embeddings where kind in ('issue', 'ask_part', 'message_block') and embedding is not null),
  many as (select kind, min(id) as id, count(*) as texts, row_number() over (partition by kind order by count(*) desc, min(id)) as n from public.embeddings where kind in ('ask_part', 'message_block') and embedding is not null group by kind, split_part(id, '#', 1))
  select w.what, kind, id, 1::bigint as texts from one cross join (values ('insert, one text'), ('update, one text'), ('delete, one text')) w(what) where n <= 10
  union all select w.what, kind, id, texts from many cross join (values ('update, all texts of the largest items'), ('delete, all texts of the largest items')) w(what) where n <= 3;
create function pg_temp.cost(what text, k text, i text) returns text language plpgsql as $$
declare j json; t numeric; n bigint; own numeric; key text := split_part(i, '#', 1); one boolean := what !~ 'all texts';
begin
  begin
    if what ~ '^update' then
      execute 'explain (analyze, buffers, format json) update public.embeddings e set embedding = o.embedding, embedded_at = clock_timestamp() from (select embedding from public.embeddings where kind = $1 and id <> $2 and embedding is not null order by id limit 1) o where e.kind = $1 and e.id = any ($3)' into j
        using k, i, case when one then array[i] else array(select id from public.embeddings where kind = k and split_part(id, '#', 1) = key and embedding is not null) end;
    elsif what ~ '^insert' then
      execute 'explain (analyze, buffers, format json) insert into public.embeddings select (jsonb_populate_record(e, jsonb_build_object(''id'', e.id || ''7377''))).* from public.embeddings e where e.kind = $1 and e.id = $2' into j using k, i;
    else
      execute 'explain (analyze, buffers, format json) delete from public.embeddings where kind = $1 and id = any ($3)' into j
        using k, i, case when one then array[i] else array(select id from public.embeddings where kind = k and split_part(id, '#', 1) = key and embedding is not null) end;
    end if;
    select coalesce(sum((x->>'Time')::numeric), 0), coalesce(max((x->>'Calls')::numeric), 0) into own, n from json_array_elements(j->0->'Triggers') x where x->>'Trigger Name' ~ '^search_vectors_';
    raise exception using errcode = 'P7377', message = concat_ws(' ', j->0->>'Execution Time', own, n);
  exception when sqlstate 'P7377' then return sqlerrm; end;
end $$;
with ran as (select what, kind, texts, pg_temp.cost(what, kind, id) as got from picked cross join generate_series(1, 3) r)
select 'with' as triggers, what, kind, max(texts) as most_texts, count(*) as runs, round((percentile_cont(0.5) within group (order by split_part(got, ' ', 1)::numeric))::numeric, 2) as ms_median, round(max(split_part(got, ' ', 1)::numeric), 2) as ms_longest,
  round((percentile_cont(0.5) within group (order by split_part(got, ' ', 2)::numeric))::numeric, 2) as of_it_in_the_triggers, max(split_part(got, ' ', 3)::numeric) as calls from ran group by what, kind order by what, kind;
rollback;
\c
begin read write;
create temporary table picked as
  with one as (select kind, id, row_number() over (partition by kind order by md5(id)) as n from public.embeddings where kind in ('issue', 'ask_part', 'message_block') and embedding is not null),
  many as (select kind, min(id) as id, count(*) as texts, row_number() over (partition by kind order by count(*) desc, min(id)) as n from public.embeddings where kind in ('ask_part', 'message_block') and embedding is not null group by kind, split_part(id, '#', 1))
  select w.what, kind, id, 1::bigint as texts from one cross join (values ('insert, one text'), ('update, one text'), ('delete, one text')) w(what) where n <= 10
  union all select w.what, kind, id, texts from many cross join (values ('update, all texts of the largest items'), ('delete, all texts of the largest items')) w(what) where n <= 3;
alter table public.embeddings disable trigger search_vectors_insert, disable trigger search_vectors_update, disable trigger search_vectors_delete;
create function pg_temp.cost(what text, k text, i text) returns text language plpgsql as $$
declare j json; t numeric; n bigint; own numeric; key text := split_part(i, '#', 1); one boolean := what !~ 'all texts';
begin
  begin
    if what ~ '^update' then
      execute 'explain (analyze, buffers, format json) update public.embeddings e set embedding = o.embedding, embedded_at = clock_timestamp() from (select embedding from public.embeddings where kind = $1 and id <> $2 and embedding is not null order by id limit 1) o where e.kind = $1 and e.id = any ($3)' into j
        using k, i, case when one then array[i] else array(select id from public.embeddings where kind = k and split_part(id, '#', 1) = key and embedding is not null) end;
    elsif what ~ '^insert' then
      execute 'explain (analyze, buffers, format json) insert into public.embeddings select (jsonb_populate_record(e, jsonb_build_object(''id'', e.id || ''7377''))).* from public.embeddings e where e.kind = $1 and e.id = $2' into j using k, i;
    else
      execute 'explain (analyze, buffers, format json) delete from public.embeddings where kind = $1 and id = any ($3)' into j
        using k, i, case when one then array[i] else array(select id from public.embeddings where kind = k and split_part(id, '#', 1) = key and embedding is not null) end;
    end if;
    select coalesce(sum((x->>'Time')::numeric), 0), coalesce(max((x->>'Calls')::numeric), 0) into own, n from json_array_elements(j->0->'Triggers') x where x->>'Trigger Name' ~ '^search_vectors_';
    raise exception using errcode = 'P7377', message = concat_ws(' ', j->0->>'Execution Time', own, n);
  exception when sqlstate 'P7377' then return sqlerrm; end;
end $$;
with ran as (select what, kind, texts, pg_temp.cost(what, kind, id) as got from picked cross join generate_series(1, 3) r)
select 'without' as triggers, what, kind, max(texts) as most_texts, count(*) as runs, round((percentile_cont(0.5) within group (order by split_part(got, ' ', 1)::numeric))::numeric, 2) as ms_median, round(max(split_part(got, ' ', 1)::numeric), 2) as ms_longest,
  round((percentile_cont(0.5) within group (order by split_part(got, ' ', 2)::numeric))::numeric, 2) as of_it_in_the_triggers, max(split_part(got, ' ', 3)::numeric) as calls from ran group by what, kind order by what, kind;
rollback;
select public.search_vectors_ready() as copy_still_ready;
