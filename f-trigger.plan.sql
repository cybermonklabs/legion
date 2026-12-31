/*
beside the joined build, on its database: what the trigger search_text_versions_inserted costs for the next version of ten items of each kind,
as the migration makes it and with its enable_sort taken away. Every insert and the change of the function are rolled back.
*/
\pset pager off
select kind, count(*) as sampled, count(*) filter (where subject_project is null or target_project_keys is null) as without_project_columns from public.search_text_versions tablesample system (2) group by kind order by kind;
\c
begin read write;
create temporary table trigger_items as with c as (select kind, id, row_number() over (partition by kind order by count(*) desc, id) as n from public.search_text_versions where kind in ('ask', 'comment', 'issue', 'message') group by kind, id) select kind, id, n from c where n in (1, 2, 3, 40, 41, 42, 400, 401, 402, 800);
create function pg_temp.next_version(k text, i text) returns text language plpgsql as $$
declare j json; t json; b json;
begin
  begin
    execute 'explain (analyze, buffers, format json) insert into public.search_text_versions select (jsonb_populate_record(v, jsonb_build_object(''event_seq'', v.event_seq + 1, ''started_at'', clock_timestamp(), ''ended_at'', ''infinity''))).* from public.search_text_versions v where v.kind = $1 and v.id = $2 order by v.event_seq desc limit 1' into j using k, i;
    select x into t from json_array_elements(j->0->'Triggers') x where x->>'Trigger Name' = 'search_text_versions_inserted';
    b := j->0->'Plan';
    raise exception using errcode = 'P7377', message = concat_ws(' ', t->>'Time', (b->>'Shared Hit Blocks')::bigint + (b->>'Shared Read Blocks')::bigint);
  exception when sqlstate 'P7377' then return sqlerrm; end;
end $$;
with ran as (select p.kind, p.n, r, pg_temp.next_version(p.kind, p.id) as got from trigger_items p cross join generate_series(1, 3) r)
select 'as built' as setting, kind, count(*) as inserts, round((percentile_cont(0.5) within group (order by split_part(got, ' ', 1)::numeric))::numeric, 2) as trigger_ms_median, round(max(split_part(got, ' ', 1)::numeric), 2) as longest,
  percentile_cont(0.5) within group (order by split_part(got, ' ', 2)::bigint) as blocks_median from ran group by kind order by kind;
rollback;
\c
begin read write;
create temporary table trigger_items as with c as (select kind, id, row_number() over (partition by kind order by count(*) desc, id) as n from public.search_text_versions where kind in ('ask', 'comment', 'issue', 'message') group by kind, id) select kind, id, n from c where n in (1, 2, 3, 40, 41, 42, 400, 401, 402, 800);
alter function public.search_text_versions_inserted() reset enable_sort;
create function pg_temp.next_version(k text, i text) returns text language plpgsql as $$
declare j json; t json; b json;
begin
  begin
    execute 'explain (analyze, buffers, format json) insert into public.search_text_versions select (jsonb_populate_record(v, jsonb_build_object(''event_seq'', v.event_seq + 1, ''started_at'', clock_timestamp(), ''ended_at'', ''infinity''))).* from public.search_text_versions v where v.kind = $1 and v.id = $2 order by v.event_seq desc limit 1' into j using k, i;
    select x into t from json_array_elements(j->0->'Triggers') x where x->>'Trigger Name' = 'search_text_versions_inserted';
    b := j->0->'Plan';
    raise exception using errcode = 'P7377', message = concat_ws(' ', t->>'Time', (b->>'Shared Hit Blocks')::bigint + (b->>'Shared Read Blocks')::bigint);
  exception when sqlstate 'P7377' then return sqlerrm; end;
end $$;
with ran as (select p.kind, p.n, r, pg_temp.next_version(p.kind, p.id) as got from trigger_items p cross join generate_series(1, 3) r)
select 'without enable_sort' as setting, kind, count(*) as inserts, round((percentile_cont(0.5) within group (order by split_part(got, ' ', 1)::numeric))::numeric, 2) as trigger_ms_median, round(max(split_part(got, ' ', 1)::numeric), 2) as longest,
  percentile_cont(0.5) within group (order by split_part(got, ' ', 2)::bigint) as blocks_median from ran group by kind order by kind;
rollback;
\c
begin read write;
create temporary table trigger_items as with c as (select kind, id, row_number() over (partition by kind order by count(*) desc, id) as n from public.search_text_versions where kind in ('ask', 'comment', 'issue', 'message') group by kind, id) select kind, id, n from c where n in (1, 2, 3, 40, 41, 42, 400, 401, 402, 800);
create function pg_temp.next_version(k text, i text) returns text language plpgsql as $$
declare j json; t json; b json;
begin
  begin
    execute 'explain (analyze, buffers, format json) insert into public.search_text_versions select (jsonb_populate_record(v, jsonb_build_object(''event_seq'', v.event_seq + 1, ''started_at'', clock_timestamp(), ''ended_at'', ''infinity''))).* from public.search_text_versions v where v.kind = $1 and v.id = $2 order by v.event_seq desc limit 1' into j using k, i;
    select x into t from json_array_elements(j->0->'Triggers') x where x->>'Trigger Name' = 'search_text_versions_inserted';
    b := j->0->'Plan';
    raise exception using errcode = 'P7377', message = concat_ws(' ', t->>'Time', (b->>'Shared Hit Blocks')::bigint + (b->>'Shared Read Blocks')::bigint);
  exception when sqlstate 'P7377' then return sqlerrm; end;
end $$;
with ran as (select p.kind, p.n, r, pg_temp.next_version(p.kind, p.id) as got from trigger_items p cross join generate_series(1, 3) r)
select 'as built' as setting, kind, count(*) as inserts, round((percentile_cont(0.5) within group (order by split_part(got, ' ', 1)::numeric))::numeric, 2) as trigger_ms_median, round(max(split_part(got, ' ', 1)::numeric), 2) as longest,
  percentile_cont(0.5) within group (order by split_part(got, ' ', 2)::bigint) as blocks_median from ran group by kind order by kind;
rollback;
\c
begin read write;
create temporary table trigger_items as with c as (select kind, id, row_number() over (partition by kind order by count(*) desc, id) as n from public.search_text_versions where kind in ('ask', 'comment', 'issue', 'message') group by kind, id) select kind, id, n from c where n in (1, 2, 3, 40, 41, 42, 400, 401, 402, 800);
alter function public.search_text_versions_inserted() reset enable_sort;
create function pg_temp.next_version(k text, i text) returns text language plpgsql as $$
declare j json; t json; b json;
begin
  begin
    execute 'explain (analyze, buffers, format json) insert into public.search_text_versions select (jsonb_populate_record(v, jsonb_build_object(''event_seq'', v.event_seq + 1, ''started_at'', clock_timestamp(), ''ended_at'', ''infinity''))).* from public.search_text_versions v where v.kind = $1 and v.id = $2 order by v.event_seq desc limit 1' into j using k, i;
    select x into t from json_array_elements(j->0->'Triggers') x where x->>'Trigger Name' = 'search_text_versions_inserted';
    b := j->0->'Plan';
    raise exception using errcode = 'P7377', message = concat_ws(' ', t->>'Time', (b->>'Shared Hit Blocks')::bigint + (b->>'Shared Read Blocks')::bigint);
  exception when sqlstate 'P7377' then return sqlerrm; end;
end $$;
with ran as (select p.kind, p.n, r, pg_temp.next_version(p.kind, p.id) as got from trigger_items p cross join generate_series(1, 3) r)
select 'without enable_sort' as setting, kind, count(*) as inserts, round((percentile_cont(0.5) within group (order by split_part(got, ' ', 1)::numeric))::numeric, 2) as trigger_ms_median, round(max(split_part(got, ' ', 1)::numeric), 2) as longest,
  percentile_cont(0.5) within group (order by split_part(got, ' ', 2)::bigint) as blocks_median from ran group by kind order by kind;
rollback;
\c
begin read write;
create temporary table trigger_items as with c as (select kind, id, row_number() over (partition by kind order by count(*) desc, id) as n from public.search_text_versions where kind in ('ask', 'comment', 'issue', 'message') group by kind, id) select kind, id, n from c where n in (1, 2, 3, 40, 41, 42, 400, 401, 402, 800);
load 'auto_explain'; set auto_explain.log_min_duration = 3; set auto_explain.log_nested_statements = on; set auto_explain.log_analyze = on; set auto_explain.log_buffers = on; set client_min_messages = log;
insert into public.search_text_versions select (jsonb_populate_record(v, jsonb_build_object('event_seq', v.event_seq + 1, 'started_at', clock_timestamp(), 'ended_at', 'infinity'))).* from public.search_text_versions v where v.kind = 'comment' and v.id = (select id from trigger_items where kind = 'comment' and n = 1) order by v.event_seq desc limit 1;
rollback;
