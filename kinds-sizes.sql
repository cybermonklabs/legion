-- kinds-sizes.sql: how large the stored texts of each kind are. Numbers only. It writes nothing but temporary tables.
-- Words, sizes and what stands outside the row: every row. Places: a sample, one version of 40 and one document of 10, by a hash of its key; the sums are the sample's, scaled up by the words.
\pset tuples_only on
\pset format unaligned
\pset fieldsep ' | '
set max_parallel_workers_per_gather = 4; set work_mem = '256MB'; set temp_buffers = '256MB';
create temp table z_k as
  select v.kind, (v.ended_at is not null and v.ended_at < 'infinity') as ended, length(v.search) as words, pg_column_size(v.search) as search_size, pg_column_size(v.body) as body_size, pg_column_toast_chunk_id(v.search) is not null as search_out, pg_column_toast_chunk_id(v.body) is not null as body_out, octet_length(v.body) as text_bytes from public.search_text_versions v
  union all
  select 'document', false, length(d.search), pg_column_size(d.search), null, pg_column_toast_chunk_id(d.search) is not null, null, null from public.document_search d;
create temp table z_p as
  select v.kind, (v.ended_at is not null and v.ended_at < 'infinity') as ended, length(v.search) as words, coalesce((select sum(cardinality(u.positions)) from unnest(v.search) u), 0) as places from public.search_text_versions v where abs(hashtext(v.kind || ' ' || v.id || ' ' || v.event_seq)) % 40 = 0
  union all
  select 'document', false, length(d.search), coalesce((select sum(cardinality(u.positions)) from unnest(d.search) u), 0) from public.document_search d where abs(hashtext(d.artifact_id::text)) % 10 = 0;
analyze z_k; analyze z_p;
select 'VERSIONS', kind, count(*), 'have an end', count(*) filter (where ended), 'have none', count(*) filter (where not ended) from z_k group by kind order by kind;
select 'WORDS', kind, case when grouping(ended) = 1 then 'all' when ended then 'ended' else 'without an end' end, 'versions', count(*), 'mean', round(avg(words), 1), 'middle', percentile_disc(.5) within group (order by words), 'p95', percentile_disc(.95) within group (order by words), 'largest', max(words), 'sum', sum(words) from z_k group by grouping sets ((kind), (kind, ended)) order by kind, grouping(ended) desc, ended;
select 'PLACES', p.kind, 'of', count(*), 'sampled: mean', round(avg(p.places), 1), 'middle', percentile_disc(.5) within group (order by p.places), 'p95', percentile_disc(.95) within group (order by p.places), 'places for each word', round(sum(p.places) / nullif(sum(p.words), 0), 2), 'sum, scaled up', round(sum(p.places) / nullif(sum(p.words), 0) * (select sum(k.words) from z_k k where k.kind = p.kind)), 'its mean words', round(avg(p.words), 1) from z_p p group by p.kind order by p.kind;
select 'STORED', kind, 'search: mean', round(avg(search_size)), 'sum', pg_size_pretty(sum(search_size)), 'outside', count(*) filter (where search_out), '| body: mean', round(avg(body_size)), 'sum', pg_size_pretty(sum(body_size)), 'outside', count(*) filter (where body_out), '| its text: mean', round(avg(text_bytes)), 'middle', percentile_disc(.5) within group (order by text_bytes) from z_k group by kind order by kind;
select 'SHORT', kind, 'at most 30 words', count(*) filter (where words <= 30), '31 to 128', count(*) filter (where words between 31 and 128), '129 to 1,000', count(*) filter (where words between 129 and 1000), 'more', count(*) filter (where words > 1000) from z_k group by kind order by kind;
select 'TABLE', t.name, 'rows', pg_size_pretty(sum(pg_relation_size(c.oid))), 'blocks', (sum(pg_relation_size(c.oid)) / 8192)::bigint, 'outside part', pg_size_pretty(sum(coalesce(pg_relation_size(nullif(c.reltoastrelid, 0)), 0))), 'its index', pg_size_pretty(sum(coalesce(pg_indexes_size(nullif(c.reltoastrelid, 0)), 0))), 'indexes', pg_size_pretty(sum(pg_indexes_size(c.oid))) from (values ('search_text_versions'), ('document_search')) t(name), lateral (select ('public.' || t.name)::regclass::oid as oid union select relid::oid from pg_partition_tree(('public.' || t.name)::regclass)) m join pg_class c on c.oid = m.oid group by t.name order by 2;
