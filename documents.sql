-- Documents up to production's number, for documents.py: {extra} of them, dated at the start of the log, so before every past time that has a log, in a project of their own.
-- Each has the text of one of the database's own documents with every word renamed, so it costs as much to test and no search of real words finds it.
begin;
set local session_replication_role = replica;
insert into public.projects select (jsonb_populate_record(p, jsonb_build_object('key', 'PADDOC', 'name', 'Documents that fill the table'))).* from public.projects p order by key limit 1;
{drop}
create temp table source on commit drop as
  select row_number() over (order by d.artifact_id) - 1 as nth, count(*) over () as many, d.search::text as said
    from public.document_search d where position('''''' in d.search::text) = 0 and position('\' in d.search::text) = 0;
create temp table made on commit drop as
  select g as nth, md5('padding document ' || g)::uuid as id, (select min(created_at) from public.events) + g * interval '1 millisecond' as at from generate_series(0, {extra} - 1) g;
insert into public.artifacts (id, slug, name, kind, created_by, created_at, project_key)
  select id, 'padding-' || nth, 'padding-' || nth || '.md', 'doc', jsonb_build_object('kind', 'session', 'id', 'fixture-agent'), at, 'PADDOC' from made;
insert into public.artifact_versions (id, artifact_id, number, markdown, authors, created_at)
  select md5('version ' || id)::uuid, id, 1, 'A document that fills the table.', '[]', at from made;
insert into public.document_search (artifact_id, number, created_at, search)
  select m.id, 1, m.at, regexp_replace(s.said, '''([^'']+)''', '''zz\1''', 'g')::tsvector from made m join source s on s.nth = m.nth % s.many;
{create};
commit;
vacuum analyze public.document_search;
analyze public.artifacts;
analyze public.artifact_versions;
select 'here', count(*), 'of them added', count(*) filter (where a.project_key = 'PADDOC'),
    'mean bytes of a text, added and not', round(avg(pg_column_size(d.search)) filter (where a.project_key = 'PADDOC')), round(avg(pg_column_size(d.search)) filter (where a.project_key is distinct from 'PADDOC'))
  from public.document_search d join public.artifacts a on a.id = d.artifact_id;
