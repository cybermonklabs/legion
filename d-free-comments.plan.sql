/*
beside the joined build, on its database: how many comments of the largest project stand shortly before the newest one, the added ones left out
*/
\timing on
select to_regclass('corpus.added') as added, to_regclass('corpus.adds') as adds;
with largest as (select project_key from public.search_text_versions where kind = 'comment' group by 1 order by count(*) desc limit 3),
  cut as (select max(started_at) - interval '6 minutes' as at from public.search_text_versions v join public.comments c on c.id::text = v.id where v.kind = 'comment' and v.event_id < 9000000000)
select v.project_key, count(*) as standing, count(*) filter (where v.id not in (select id::text from corpus.added)) as not_added,
  count(*) filter (where v.id not in (select id::text from corpus.added) and c.deleted_at is null) as usable
from public.search_text_versions v join public.comments c on c.id::text = v.id, cut
where v.kind = 'comment' and v.project_key in (select project_key from largest) and v.started_at <= cut.at
  and not exists (select from public.search_text_versions n where n.kind = v.kind and n.id = v.id and n.event_seq > v.event_seq and n.started_at <= cut.at)
group by 1 order by 2 desc;
select a.kind, count(*) from corpus.adds a where a.grp = 35 and a.source = 'v' and a.what = 1 group by 1 order by 1;
