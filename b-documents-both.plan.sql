/*
beside the joined build, on its database
*/
\timing on
select count(*) as documents, count(v.artifact_id) as with_first_version, count(*) filter (where v.created_at < a.created_at) as first_older, max(a.created_at - v.created_at) as largest_gap, min(a.created_at) as oldest from public.artifacts a left join public.artifact_versions v on v.artifact_id = a.id and v.number = 1;
select min(created_at) + interval '1 second' as cut from public.artifacts \gset
\echo CUT :cut
\echo OLD FORM, documents shown at the oldest time
explain (analyze, buffers) select count(*) from public.artifacts a where a.created_at <= :'cut' or (select v.created_at from public.artifact_versions v where v.artifact_id = a.id and v.number = 1) <= :'cut';
explain (analyze, buffers) select count(*) from public.artifacts a where a.created_at <= :'cut' or (select v.created_at from public.artifact_versions v where v.artifact_id = a.id and v.number = 1) <= :'cut';
\echo NEW FORM
explain (analyze, buffers) select count(*) from public.artifacts a where a.created_at <= :'cut' or (a.created_at <= :'cut'::timestamptz + interval '1 hour' and (select v.created_at from public.artifact_versions v where v.artifact_id = a.id and v.number = 1) <= :'cut');
explain (analyze, buffers) select count(*) from public.artifacts a where a.created_at <= :'cut' or (a.created_at <= :'cut'::timestamptz + interval '1 hour' and (select v.created_at from public.artifact_versions v where v.artifact_id = a.id and v.number = 1) <= :'cut');
\echo BEFORE #17411, the row alone
explain (analyze, buffers) select count(*) from public.artifacts a where a.created_at <= :'cut';
