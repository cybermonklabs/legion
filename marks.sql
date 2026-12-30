with token as (select token from public.search_text_versions_fill where id = 1), replaced as (
  select k.id, k.event_seq, (select s.spec_vector from public.search_text_versions_spec s where s.id = k.id and s.event_seq = k.event_seq and s.fill_token = (select token from token)) as mark
    from public.search_text_versions k where k.kind = 'issue' and exists (select from public.search_text_versions l where l.kind = 'issue' and l.id = k.id and l.event_seq > k.event_seq))
select count(*), count(*) filter (where mark = 'version'), count(*) filter (where mark = 'row'), count(*) filter (where mark is null), (select count(*) from public.search_text_versions where kind = 'issue') from replaced;
