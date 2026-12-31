with texts as materialized (select kind, id, min(started_at) as first, max(started_at) as last from public.search_text_versions group by 1, 2),
  newest as (select max(last) as at, min(first) as oldest, count(*) as every from texts)
select 'CUT', c.days || ' days before the newest text:', count(t.id) || ' of ' || n.every || ' texts stood then,', count(t.id) filter (where t.last > n.at - c.days * interval '1 day') || ' of them changed later,', 'the history spans ' || round(extract(epoch from n.at - n.oldest) / 86400, 1) || ' days'
from newest n cross join (values (0), (1), (3), (6), (9), (12), (15), (20), (25), (30), (90)) c(days) left join texts t on t.first <= n.at - c.days * interval '1 day'
group by c.days, n.every, n.at, n.oldest order by c.days;
