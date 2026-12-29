-- For the small database alone: as many texts, comments and own documents as the full-size one has before its fills, so that the fills after it join what they join there.
\set ON_ERROR_STOP 1
set session_replication_role = replica;
select 489889 - (select count(*) from public.search_text_versions) as need, 147797 - (select count(distinct id) from public.search_text_versions where kind = 'comment') as fresh,
  (select count(distinct id) from public.search_text_versions where kind = 'comment') as held, (select max(event_seq) from public.search_text_versions) as last, (select max(started_at) from public.search_text_versions) as latest, 
  (select indexdef from pg_indexes where indexname = 'search_text_versions_search') as gin \gset
drop index public.search_text_versions_search;
insert into public.search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
  select c.kind, md5('source ' || p.k % :fresh)::uuid::text, c.issue_key, c.project_key, 9000000000 + p.k, :last + 1 + p.k, :'latest'::timestamptz + interval '1 day' + p.k * interval '1 millisecond', c.body, c.body_from, c.spec_artifact_id, c.spec_version, c.search
    from generate_series(0, :need - 1) p(k) join (select *, row_number() over (order by id) - 1 as nth from (select distinct on (id) * from public.search_text_versions where kind = 'comment' order by id, event_seq desc) l) c on c.nth = (p.k % :held)::bigint;
set maintenance_work_mem = '4GB';
:gin;
vacuum analyze public.search_text_versions;
select 'BIGSOURCE ' || count(*) || ' texts, ' || count(distinct id) filter (where kind = 'comment') || ' comments' from public.search_text_versions;
