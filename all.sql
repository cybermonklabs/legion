set maintenance_work_mem = '2GB';
set max_parallel_maintenance_workers = 4;

create table public.search_text_versions_ended (
  like public.search_text_versions including defaults including constraints including storage including compression,
  ended_at timestamptz not null
);

-- ended_at is the smallest start among the later versions of the item: the version stood at each time
-- from started_at on that lies before it.
insert into public.search_text_versions_ended
select v.*, coalesce((select min(l.started_at) from public.search_text_versions l
                       where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq), 'infinity')
  from public.search_text_versions v;

alter table public.search_text_versions_ended add primary key (kind, id, event_seq);
create index on public.search_text_versions_ended using gin (search) with (fastupdate = off);
analyze public.search_text_versions_ended;

reset maintenance_work_mem;
reset max_parallel_maintenance_workers;

create table public.search_halves (
  kind text not null check (kind in ('issue', 'ask_part', 'message_block')),
  id text not null,
  model text not null,
  embedded_at timestamptz not null,
  project_key text,
  covers text[],
  embedding public.halfvec(1536) not null,
  primary key (kind, id)
) with (toast_tuple_target = 8160);
alter table public.search_halves alter column embedding set storage plain;
create index search_halves_project on public.search_halves (kind, project_key);
create index search_halves_embedded on public.search_halves (kind, embedded_at);

create function public.search_halves_nearest_first(p_kind text, p_model text, p_by timestamptz, p_project text, p_query public.vector, p_first integer)
  returns table (id text, covers text[], distance double precision)
  language plpgsql stable rows 4000
  set plan_cache_mode = force_custom_plan
  set max_parallel_workers_per_gather = 2
  set parallel_setup_cost = 10
  set parallel_tuple_cost = 0
  set min_parallel_index_scan_size = 0
  set work_mem = '32MB'
as $$
declare
  v_query constant public.halfvec(1536) := public.l2_normalize(p_query)::public.halfvec(1536);
begin
  return query
    select compared.id, compared.covers, 1 + compared.apart
      from (select x.id, x.covers, x.embedding <#> v_query as apart
              from public.search_halves x
             where x.kind = p_kind and x.model = p_model and x.embedded_at <= p_by
               and (p_project is null or x.project_key = p_project)
             order by x.embedding <#> v_query, x.id
             limit p_first) compared;
end
$$;

do $$
begin
  if exists (select from public.embeddings e
              where e.kind in ('issue', 'ask_part', 'message_block') and e.embedding is not null
                and e.model is not null and e.embedded_at is not null
                and public.vector_norm(e.embedding) not between 0.001 and 1000) then
    raise exception 'a vector is too short or too long for the bound of its rounded copy';
  end if;
end
$$;

insert into public.search_halves (kind, id, model, embedded_at, project_key, covers, embedding)
select e.kind, e.id, e.model, e.embedded_at, e.project_key, e.covers, public.l2_normalize(e.embedding)::public.halfvec(1536)
  from public.embeddings e
 where e.kind in ('issue', 'ask_part', 'message_block')
   and e.embedding is not null and e.model is not null and e.embedded_at is not null
 order by e.kind, e.id;
analyze public.search_halves;

create function public.search_halves_ready() returns boolean language sql stable as $$ select true $$;
