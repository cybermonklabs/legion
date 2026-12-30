/*
beside any commit: this only reads. The question of 96c871d3, documents-project-first.sql, with the values of search 35, whose words the fixture made
*/
\set tsq '''q1252'' <-> ''q1001'' <-> ''q1002'' <-> ''q1253'' | ''q1255'' <3> ''q1003'' <2> ''q1254'' | ''q1257'' <-> ''q1256'' | ''q1258'' <-> ''q1259'''
\set project 'SOMUVO'
\set cut '2026-11-24 13:36:55.812227+00'
\echo :tsq
begin transaction read only;
set local jit = off;
\echo the documents that hold the words, and how many of them are in the project
select count(*) as hold_the_words, count(*) filter (where a.project_key = :'project') as in_the_project,
       count(*) filter (where v.search @@ :'tsq'::tsquery) as hold_the_phrase
  from document_search v join artifacts a on a.id = v.artifact_id
 where v.search @@ regexp_replace(querytree(:'tsq'::tsquery), '<[0-9]*-?>', '&', 'g')::tsquery and v.created_at <= :'cut' and a.kind = 'doc';
\echo today: the phrase first
explain (analyze, buffers)
select a.id from document_search v join artifacts a on a.id = v.artifact_id
 where v.search @@ :'tsq'::tsquery and v.created_at <= :'cut' and a.kind = 'doc' and a.project_key = :'project';
\echo proposed: the words from the index, then the project, the phrase last
explain (analyze, buffers)
with words as materialized (select regexp_replace(querytree(:'tsq'::tsquery), '<[0-9]*-?>', '&', 'g')::tsquery as tsq),
ours as materialized (select a.id from artifacts a where a.kind = 'doc' and a.project_key = :'project' and a.created_at <= :'cut')
select held.id from (
  select ours.id, v.search from document_search v join ours on ours.id = v.artifact_id
   where v.search @@ (select tsq from words) and v.created_at <= :'cut' offset 0) held
 where held.search @@ :'tsq'::tsquery;
rollback;
