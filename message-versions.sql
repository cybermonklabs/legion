\pset footer off
\timing on
-- is a message that was never edited the same text in all its stored versions? ids and times alone, no text
create temp table told as
select m.id, m.created_at, v.n, v.since, v.differ
  from public.messages m
  left join lateral (select count(*) as n, min(n.started_at) as since, count(*) filter (where n.body is distinct from m.body) as differ
                       from public.search_text_versions n
                      where n.kind = 'message' and n.id = m.id::text having count(*) > 0) v on true
 where m.edited_at is null and m.deleted_at is null;
select count(*) as messages, count(*) filter (where n is null) as without_version, count(*) filter (where differ > 0) as another_text,
       count(*) filter (where since > created_at) as version_begins_later, count(*) filter (where since > created_at + interval '1 second') as more_than_a_second_later,
       max(since - created_at) as latest, count(*) filter (where n > 1) as more_than_one_version
  from told;
(select 'without a version' as what, id, created_at, since, n from told where n is null order by created_at desc limit 5)
union all (select 'another text', id, created_at, since, n from told where differ > 0 order by created_at desc limit 5)
union all (select 'begins later', id, created_at, since, n from told where since > created_at order by since - created_at desc limit 5);
select count(*) as edited_or_deleted from public.messages where edited_at is not null or deleted_at is not null;
