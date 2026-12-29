-- Documents up to production's number, for documents.py: {extra} of them, dated at the start of the log, so before every past time that has a log, in a project of their own.
-- Each is one of the database's own documents with every letter and digit of its text exchanged for another letter, never a vowel, so its length stays and no search of real words finds it. The vector comes from that text by the server's own expression, as artifact_versions_search and artifact_versions_document_search write it. No event is written.
begin;
set local session_replication_role = replica;
set local work_mem = '512MB';
insert into public.projects select (jsonb_populate_record(p, jsonb_build_object('key', 'PADDOC', 'name', 'Documents that fill the table'))).* from public.projects p order by key limit 1;
{drop}
create temp table source on commit drop as
  select row_number() over (order by artifact_id) - 1 as nth, count(*) over () as many, said, public.search_vector('', public.search_document_text(said)) as search
    from (select d.artifact_id, translate(lower(v.markdown), 'bcdfghjklmnpqrstvwxzaeiouy0123456789', 'dfghjklmnpqrstvwxzbcbcdfghjklmnpqrst') as said
            from public.document_search d join public.artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.number where v.markdown is not null order by 1 limit {extra}) t;
create temp table made on commit drop as
  select g as nth, md5('padding document ' || g)::uuid as id, (select min(created_at) from public.events) + g * interval '1 millisecond' as at from generate_series(0, {extra} - 1) g;
insert into public.artifacts (id, slug, name, kind, created_by, created_at, project_key)
  select id, 'padding-' || nth, 'padding-' || nth || '.md', 'doc', jsonb_build_object('kind', 'session', 'id', 'fixture-agent'), at, 'PADDOC' from made;
insert into public.artifact_versions (id, artifact_id, number, markdown, authors, created_at, search)
  select md5('version ' || m.id)::uuid, m.id, 1, s.said, '[]', m.at, s.search from made m join source s on s.nth = m.nth % s.many;
insert into public.document_search (artifact_id, number, created_at, search)
  select v.artifact_id, v.number, v.created_at, v.search from made m join public.artifact_versions v on v.artifact_id = m.id;
{create};
commit;
vacuum analyze public.document_search;
analyze public.artifacts;
analyze public.artifact_versions;
select case when a.project_key = 'PADDOC' then 'added' else 'own' end, count(*), 'bytes of text', round(avg(octet_length(v.markdown))), percentile_disc(array[0.5, 0.9, 0.99]) within group (order by octet_length(v.markdown)),
    'bytes of vector', round(avg(pg_column_size(d.search))), percentile_disc(array[0.5, 0.9, 0.99]) within group (order by pg_column_size(d.search)), 'words', round(avg(length(d.search)))
  from public.document_search d join public.artifacts a on a.id = d.artifact_id left join public.artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.number group by 1 order by 1;
