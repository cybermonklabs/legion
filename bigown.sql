-- For the small database alone: the documents that a first fill added become its own, under other names, so that a second fill can add those of the full size.
\set ON_ERROR_STOP 1
begin;
set local session_replication_role = replica;
create temp table moved on commit drop as select id, md5('own ' || id)::uuid as own from public.artifacts where project_key = 'PADDOC';
analyze moved;
update public.document_search d set artifact_id = m.own from moved m where m.id = d.artifact_id;
update public.artifact_versions v set artifact_id = m.own, id = md5('own ' || v.id)::uuid from moved m where m.id = v.artifact_id;
update public.artifacts a set id = m.own, slug = 'own-' || a.slug, project_key = 'PADSRC' from moved m where m.id = a.id;
update public.projects set key = 'PADSRC' where key = 'PADDOC';
commit;
vacuum analyze public.document_search;
select 'BIGSOURCE ' || count(*) || ' documents' from public.document_search;
