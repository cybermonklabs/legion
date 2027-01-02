set jit=off; set plan_cache_mode=force_generic_plan;
prepare a as select count(*), count(distinct (from_kind,from_id)) from text_links l where l.to_kind='issue' and l.to_id collate "C" = $1 and l.kind='mentions';
-- each source once, looked up as a set
prepare b as with sources as materialized (select l.from_kind, l.from_id, count(*) n from text_links l where l.to_kind='issue' and l.to_id collate "C" = $1 group by 1,2)
select (select sum(s.n) from sources s where s.from_kind='comment' and exists(select from comments c where c.id=s.from_id and c.issue_key is distinct from $1 offset 0)) c,
 (select sum(s.n) from sources s where s.from_kind='ask' and exists(select from asks c where c.id=s.from_id and c.issue_key is distinct from $1 offset 0)) k,
 (select sum(s.n) from sources s where s.from_kind='artifact' and exists (select from artifacts a where a.id=s.from_id offset 0)) d;
-- as b, joined
prepare c as with sources as materialized (select l.from_kind, l.from_id, count(*) n from text_links l where l.to_kind='issue' and l.to_id collate "C" = $1 group by 1,2)
select (select sum(s.n) from sources s join comments c on c.id=s.from_id where s.from_kind='comment' and c.issue_key is distinct from $1) c,
 (select sum(s.n) from sources s join asks c on c.id=s.from_id where s.from_kind='ask' and c.issue_key is distinct from $1) k,
 (select sum(s.n) from sources s join artifacts a on a.id=s.from_id where s.from_kind='artifact') d;
\timing on
execute a('NEAR-9001');
execute a('NEAR-9001');
execute b('NEAR-9001');
execute b('NEAR-9001');
execute b('NEAR-9001');
execute c('NEAR-9001');
execute c('NEAR-9001');
execute c('NEAR-9001');
\timing off
explain (analyze, buffers, timing off, costs off) execute b('NEAR-9001');
