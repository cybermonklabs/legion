-- Documents up to production's number, for plant4.py fill: {extra} of them, dated before the first event of the log, in a project of their own. The words that the rows are owed (corpus.papers) stand at the head of their texts.
-- Each is one of the database's own documents with every letter and digit of its text exchanged for another letter, never a vowel, so its length stays and no search of real words finds it. The vector comes from that text by the server's own expression, as artifact_versions_search and artifact_versions_document_search write it. No event is written.
begin;
set local session_replication_role = replica;
set local work_mem = '512MB';
set local maintenance_work_mem = '4GB';
insert into public.projects select (jsonb_populate_record(p, jsonb_build_object('key', 'PADDOC', 'name', 'Documents that fill the table'))).* from public.projects p order by key limit 1;
{drop}
create temp table source on commit drop as
  select row_number() over (order by artifact_id) - 1 as nth, count(*) over () as many, said, public.search_vector('', public.search_document_text(said)) as search
    from (select d.artifact_id, translate(lower(v.markdown), 'bcdfghjklmnpqrstvwxzaeiouy0123456789', 'dfghjklmnpqrstvwxzbcbcdfghjklmnpqrst') as said
            from public.document_search d join public.artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.number where v.markdown is not null order by 1 limit {extra}) t;
create temp table made on commit drop as
  select g as nth, md5('padding document ' || g)::uuid as id, (select min(created_at) from public.events) - ({extra} - g) * interval '1 millisecond' as at,
    (select string_agg(p.words, ' ' order by p.first) from corpus.papers p where (g - p.first + {extra}) % {extra} < p.many) as words from generate_series(0, {extra} - 1) g;
analyze source;
analyze made;
insert into public.artifacts (id, slug, name, kind, created_by, created_at, project_key, ref_key)
  select id, 'padding-' || nth, 'padding-' || nth || '.md', 'doc', jsonb_build_object('kind', 'session', 'id', 'fixture-agent'), at, 'PADDOC', 'PADDOC/padding-' || nth from made;
-- No trigger runs here, so ref_key is written above as the trigger artifacts_ref_key writes it: the server reads a document through it, and answers 500 where it is empty.
do $$ begin if exists (select from public.artifacts where project_key = 'PADDOC' and ref_key is distinct from coalesce(issue_key, project_key, 'agent/' || session_id) || '/' || slug) then raise exception 'PROVES NOTHING: an added document has no ref_key as the server writes it'; end if; end $$;
insert into public.artifact_versions (id, artifact_id, number, markdown, authors, created_at, search)
  select md5('version ' || m.id)::uuid, m.id, 1, coalesce(m.words || E'\n\n', '') || s.said, '[]', m.at, case when m.words is null then s.search else public.search_vector('', public.search_document_text(m.words || E'\n\n' || s.said)) end from made m join source s on s.nth = m.nth % (select count(*) from source);
insert into public.document_search (artifact_id, number, created_at, search)
  select v.artifact_id, v.number, v.created_at, v.search from made m join public.artifact_versions v on v.artifact_id = m.id;
{create};
commit;
vacuum analyze public.document_search;
analyze public.artifacts;
analyze public.artifact_versions;
select case when a.project_key = 'PADDOC' then 'added' else 'own' end, count(*), 'bytes of text', round(avg(octet_length(v.markdown))), percentile_disc(array[0.5, 0.9, 0.99]) within group (order by octet_length(v.markdown)),
    'bytes of vector', round(avg(pg_column_size(d.search))), percentile_disc(array[0.5, 0.9, 0.99]) within group (order by pg_column_size(d.search)), 'words', round(avg(length(d.search))),
    'before any planted word: bytes of vector', round(avg(pg_column_size(v.search))), 'words', round(avg(length(v.search)))
  from public.document_search d join public.artifacts a on a.id = d.artifact_id left join public.artifact_versions v on v.artifact_id = d.artifact_id and v.number = d.number group by 1 order by 1;
