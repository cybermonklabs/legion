set jit=off; set plan_cache_mode=force_generic_plan;
prepare top as with newest as materialized (
 select l.from_kind, l.from_id, max(l.created_at) as at from text_links l where l.to_kind='issue' and l.to_id collate "C" = $1
 group by 1,2 order by 3 desc limit $2)
select l.kind, l.from_kind, l.from_id, l.block_id, l.created_at from newest n
cross join lateral (select * from text_links l where l.from_kind=n.from_kind and l.from_id=n.from_id and l.to_kind='issue' and l.to_id collate "C" = $1 offset 0) l
order by l.created_at desc, l.kind, l.from_kind, l.from_id;
\timing on
explain (analyze, buffers, timing off) execute top('NEAR-9001', 64);
\o /dev/null
execute top('NEAR-9001', 64);
execute top('NEAR-9001', 64);
execute top('NEAR-9001', 64);
\o
