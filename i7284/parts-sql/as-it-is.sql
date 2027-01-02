-- as-it-is: what the walks and the reads of rows cost for comments and documents in one large project.
-- psql "$DSN" -X -q -v project=KEY [-v vector_ids=KEY-1,KEY-2,...] -f as-it-is.sql
-- It asks with the stored vectors of 20 issues of the project: the named ones, else 20 that it picks.
-- It writes temporary tables only. Its output holds times, node names, rows and pages, and no vector and no text.
-- Needs psql 11 or later, the migrations of January's server, and the graphs of both kinds built.
-- How the server of main differs from these statements, which are built from January's code:
--   walk            main also looks up each tested row in embedding_queue, to leave out a text that waits for a
--                   new vector, and for comments tests that the comment has an issue or a document. So main's walk
--                   costs somewhat more than this one.
--   untested walk   the same on main. It tests nothing.
--   rows            main's has the same two tests more, so it costs somewhat more than this one. The read of the
--                   vectors, which compares each row by all its numbers, is the same.
--   the cut         in 700-exact-rows, the server chooses the 700 rows by a score in its own program. This file
--                   takes the 700 nearest by the signs of the vectors, so some rows differ, and their number does not.
-- The server sends each statement once. This file runs each three times and times the second.
\set ON_ERROR_STOP on
\pset pager off
\if :{?vector_ids}
\else
\set vector_ids ''
\endif
set statement_timeout = 0;
set idle_in_transaction_session_timeout = 0;
set transaction_timeout = 0;
create temp table copy_vectors as
select row_number() over (order by id) as n, project_key as project, model, embedding::text as vector,
       binary_quantize(subvector(embedding, 1, 1024))::text as bits
  from (select * from meaning_vectors
         where project_key = :'project' and kind = 'issue' and embedding is not null
           and (:'vector_ids' = '' or id = any(string_to_array(:'vector_ids', ',')))
         order by md5(id) limit 20) v;
select count(*) as vectors from copy_vectors;
create temp table copy_statements (kind text, name text, settings text[], body text);
insert into copy_statements values
('document', 'walk', '{"set local client_connection_check_interval = ''1s''","set local pg_textsearch.memtable_cache_enabled = off","set local hnsw.ef_search = 400","set local hnsw.iterative_scan = relaxed_order","set local plan_cache_mode = force_custom_plan","set local hnsw.ef_search = 1000","set local enable_sort = off"}', $copysql$/* meaning walk document */
with q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace('how the copy is measured', '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         'how'::text as term, '{}'::text[] as own_keys,
         ''::text as status_filter, ''::text as author_filter, NULL::timestamptz as updated_since,
         '{"person":null,"session":null,"open":true,"all":true,"sees":[],"private":false,"lists":[]}'::jsonb as viewer, %3$L::text as projects),
meaning_vector_graphs as materialized (
  select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid)
                                         and pg_partition_root(c.oid) is not null end), false) as current
    from unnest(array[%3$L::text]) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_document_hnsw'
),
meaning_document_walk as materialized (
  select v.id as meaning_id, v.owner_id as meaning_owner, v.project_key as meaning_project, (v.document_bits <~> %4$L::bit(1024))::float8 as meaning_distance
    from meaning_vectors v
    join lateral (select * from artifacts a where a.id = (case when v.owner_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.owner_id)::uuid end) limit 1) a on true
    left join lateral (select * from issues i where i.key = a.issue_key limit 1) i on true
    join lateral (select * from projects p where p.key = a.project_key limit 1) p on true
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true
    join lateral (select e.id, e.covers from embeddings e
                   where e.kind = 'document_block' and e.id = v.id and e.embedding is not null and e.model = %2$L
                     and (nullif(e.embedded_hash = e.content_hash, false) is not null)
                   limit 1) e on true, q
   where (select current from meaning_vector_graphs) and v.project_key = %3$L and v.kind = 'document_block' and v.model = %2$L
     and a.kind = 'doc' and (nullif(a.project_key = v.project_key, false) is not null)
     and (nullif(not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null), false) is not null)
     and (true or NULL::jsonb is null)
     and not exists (
           select from unnest(e.covers) covered(block_id)
            where not (not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'block' and hidden_node.id = a.ref_key || '#' || covered.block_id and /* visibility predicate: block */hidden_node.visibility <> 'project' and not /* visibility predicate: block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', (NULL::jsonb -> 'author')->>'kind', 'id', case when (NULL::jsonb -> 'author')->>'kind' = 'person' then user_threads_login((NULL::jsonb -> 'author')->>'id') else (NULL::jsonb -> 'author')->>'id' end), false)) and true)))
         )
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then p.key end))), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or ds.created_at >= q.updated_since)
   order by v.document_bits <~> %4$L::bit(1024)
   limit 1700
),
meaning_arms_unread as (select true, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text, %1$L::text, NULL::text, NULL::text, NULL::text)
select (select current from meaning_vector_graphs), coalesce((select jsonb_agg(to_jsonb(x)) from meaning_document_walk x), '[]')::text$copysql$),
('document', 'untested walk', '{"set local client_connection_check_interval = ''1s''","set local pg_textsearch.memtable_cache_enabled = off","set local hnsw.ef_search = 400","set local hnsw.iterative_scan = relaxed_order","set local plan_cache_mode = force_custom_plan","set local hnsw.ef_search = 1000","set local enable_sort = off"}', $copysql$/* meaning untested walk document */
with q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace('how the copy is measured', '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         'how'::text as term, '{}'::text[] as own_keys,
         ''::text as status_filter, ''::text as author_filter, NULL::timestamptz as updated_since,
         '{"person":null,"session":null,"open":true,"all":true,"sees":[],"private":false,"lists":[]}'::jsonb as viewer, %3$L::text as projects),
meaning_vector_graphs as materialized (
  select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid)
                                         and pg_partition_root(c.oid) is not null end), false) as current
    from unnest(array[%3$L::text]) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_document_hnsw'
),
meaning_document_walk as materialized (
  select v.id as meaning_id, v.owner_id as meaning_owner, v.project_key as meaning_project, (v.document_bits <~> %4$L::bit(1024))::float8 as meaning_distance
    from meaning_vectors v
   where (select current from meaning_vector_graphs) and v.project_key = %3$L and v.kind = 'document_block' and v.model = %2$L
   order by v.document_bits <~> %4$L::bit(1024)
   limit 1700
),
meaning_arms_unread as (select true, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text, %1$L::text, NULL::text, NULL::text, NULL::text, NULL::text)
select (select current from meaning_vector_graphs), coalesce((select jsonb_agg(to_jsonb(x)) from meaning_document_walk x), '[]')::text$copysql$),
('document', 'rows', '{"set local client_connection_check_interval = ''1s''","set local pg_textsearch.memtable_cache_enabled = off","set local hnsw.ef_search = 400","set local hnsw.iterative_scan = relaxed_order","set local plan_cache_mode = force_custom_plan","set local hnsw.ef_search = 400","set local enable_sort = on"}', $copysql$/* meaning rows document */
with q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace('how the copy is measured', '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         'how'::text as term, '{}'::text[] as own_keys,
         ''::text as status_filter, ''::text as author_filter, NULL::timestamptz as updated_since,
         '{"person":null,"session":null,"open":true,"all":true,"sees":[],"private":false,"lists":[]}'::jsonb as viewer, %3$L::text as projects),
meaning_document_candidates as (
  select a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, ds.created_at) as updated_at, coalesce(v.distance, (select c.embedding <=> %1$L::vector::halfvec(1536) from meaning_vectors c
           where c.project_key = v.project_key and c.project_key = any(%9$L::text[]) and c.kind = 'document_block' and c.id = v.id)) as distance, v.n
    from unnest(%5$L::text[], %6$L::text[], %7$L::text[], %8$L::float8[]) with ordinality as v(project_key, id, owner_id, distance, n)
    join lateral (select * from artifacts a where a.id = (case when v.owner_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.owner_id)::uuid end) limit 1) a on true
    left join lateral (select * from issues i where i.key = a.issue_key limit 1) i on true
    join lateral (select * from projects p where p.key = a.project_key limit 1) p on true
    join lateral (select ds.created_at from document_search ds where ds.artifact_id = a.id limit 1) ds on true
    join lateral (select e.id, e.covers from embeddings e
                   where e.kind = 'document_block' and e.id = v.id and e.embedding is not null and e.model = %2$L
                     and (nullif(e.embedded_hash = e.content_hash, false) is not null)
                   limit 1) e on true, q
   where true
     and a.kind = 'doc' and (nullif(a.project_key = v.project_key, false) is not null)
     and (nullif(not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null), false) is not null)
     and (true or NULL::jsonb is null)
     and not exists (
           select from unnest(e.covers) covered(block_id)
            where not (not exists (select 1 from graph_nodes hidden_node where hidden_node.kind = 'block' and hidden_node.id = a.ref_key || '#' || covered.block_id and /* visibility predicate: block */hidden_node.visibility <> 'project' and not /* visibility predicate: block */((hidden_node.visibility <> 'author' or coalesce(case
		when coalesce(hidden_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'owner') else hidden_node.made_by->>'owner' end)
		when hidden_node.made_by->>'kind' = 'user' and coalesce(hidden_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'id', '') <> ''
		     and (coalesce(hidden_node.made_by->>'kind', '') <> 'session' or hidden_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(hidden_node.made_by->>'kind', ''), 'id', case when coalesce(hidden_node.made_by->>'kind', '') = 'person' then user_threads_login(hidden_node.made_by->>'id') else hidden_node.made_by->>'id' end)
		when coalesce(hidden_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(hidden_node.made_by->>'service') else hidden_node.made_by->>'service' end)
	end = jsonb_build_object('kind', (NULL::jsonb -> 'author')->>'kind', 'id', case when (NULL::jsonb -> 'author')->>'kind' = 'person' then user_threads_login((NULL::jsonb -> 'author')->>'id') else (NULL::jsonb -> 'author')->>'id' end), false)) and true)))
         )
     and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce((q.viewer::jsonb->>'all')::boolean, false) or (q.viewer::jsonb->'sees') ? ((case when e.id is not null then p.key end))), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or ds.created_at >= q.updated_since)
),
meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_document_candidates where 1 - distance >= 0.25
   order by meaning_document_candidates.id, r desc, window_id
),
meaning_arms_unread as (select true, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text)
select true, jsonb_build_object('passed', (select jsonb_agg(jsonb_build_array(n, distance)) from meaning_document_candidates),
  'shown', (select jsonb_agg(to_jsonb(a)) from meaning_document a(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)))::text$copysql$),
('comment', 'walk', '{"set local client_connection_check_interval = ''1s''","set local pg_textsearch.memtable_cache_enabled = off","set local hnsw.ef_search = 400","set local hnsw.iterative_scan = relaxed_order","set local plan_cache_mode = force_custom_plan","set local hnsw.ef_search = 1000","set local enable_sort = off"}', $copysql$/* meaning walk comment */
with q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace('how the copy is measured', '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         'how'::text as term, '{}'::text[] as own_keys,
         ''::text as status_filter, ''::text as author_filter, NULL::timestamptz as updated_since,
         '{"person":null,"session":null,"open":true,"all":true,"sees":[],"private":false,"lists":[]}'::jsonb as viewer, %3$L::text as projects),
meaning_vector_graphs as materialized (
  select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid)
                                         and pg_partition_root(c.oid) is not null end), false) as current
    from unnest(array[%3$L::text]) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_comment_hnsw'
),
meaning_comment_walk as materialized (
  select v.id as meaning_id, v.owner_id as meaning_owner, v.project_key as meaning_project, (v.comment_bits <~> %4$L::bit(1024))::float8 as meaning_distance
    from meaning_vectors v
    join lateral (select * from comments c where c.id = (case when v.owner_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.owner_id)::uuid end) limit 1) c on true
    left join lateral (select * from issues i where i.key = c.issue_key limit 1) i on true
    left join lateral (select * from artifacts a where a.id = c.artifact_id limit 1) a on true
    left join lateral (select * from projects p where p.key = a.project_key limit 1) p on true
    join lateral (select e.id, e.covers from embeddings e
                   where e.kind = 'comment_block' and e.id = v.id and e.embedding is not null and e.model = %2$L
                     and (nullif(e.embedded_hash = e.content_hash, false) is not null)
                   limit 1) e on true, q
   where (select current from meaning_vector_graphs) and v.project_key = %3$L and v.kind = 'comment_block' and v.model = %2$L
     and c.deleted_at is null and (nullif(not ((c.author->>'kind' = 'system' and c.author->>'id' = 'parent-status-rule') is true), false) is not null)
     and (nullif(coalesce(i.project_key, p.key) = v.project_key, false) is not null)
     and (true or NULL::jsonb is null)
     and (true or NULL::jsonb is null)
     and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, p.key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(i.project_key, p.key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party not like 'session:%%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(c.edited_at, c.created_at) >= q.updated_since)
   order by v.comment_bits <~> %4$L::bit(1024)
   limit 3000
),
meaning_arms_unread as (select true, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text, %1$L::text, NULL::text, NULL::text, NULL::text)
select (select current from meaning_vector_graphs), coalesce((select jsonb_agg(to_jsonb(x)) from meaning_comment_walk x), '[]')::text$copysql$),
('comment', 'untested walk', '{"set local client_connection_check_interval = ''1s''","set local pg_textsearch.memtable_cache_enabled = off","set local hnsw.ef_search = 400","set local hnsw.iterative_scan = relaxed_order","set local plan_cache_mode = force_custom_plan","set local hnsw.ef_search = 1000","set local enable_sort = off"}', $copysql$/* meaning untested walk comment */
with q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace('how the copy is measured', '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         'how'::text as term, '{}'::text[] as own_keys,
         ''::text as status_filter, ''::text as author_filter, NULL::timestamptz as updated_since,
         '{"person":null,"session":null,"open":true,"all":true,"sees":[],"private":false,"lists":[]}'::jsonb as viewer, %3$L::text as projects),
meaning_vector_graphs as materialized (
  select coalesce(bool_and(case when x.oid is null then false
                                    else x.oid = to_regclass(format('public.%%I', x.relname))::oid
                                         and x.relfilenode = pg_relation_filenode(x.oid)
                                         and c.relfilenode = pg_relation_filenode(c.oid)
                                         and pg_partition_root(c.oid) is not null end), false) as current
    from unnest(array[%3$L::text]) k
    left join pg_class c on c.relnamespace = 'public'::regnamespace and c.relname = public.meaning_vectors_partition_name(k)
    left join pg_class x on x.relnamespace = c.relnamespace and x.relname = c.relname || '_comment_hnsw'
),
meaning_comment_walk as materialized (
  select v.id as meaning_id, v.owner_id as meaning_owner, v.project_key as meaning_project, (v.comment_bits <~> %4$L::bit(1024))::float8 as meaning_distance
    from meaning_vectors v
   where (select current from meaning_vector_graphs) and v.project_key = %3$L and v.kind = 'comment_block' and v.model = %2$L
   order by v.comment_bits <~> %4$L::bit(1024)
   limit 3000
),
meaning_arms_unread as (select true, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text, %1$L::text, NULL::text, NULL::text, NULL::text, NULL::text)
select (select current from meaning_vector_graphs), coalesce((select jsonb_agg(to_jsonb(x)) from meaning_comment_walk x), '[]')::text$copysql$),
('comment', 'rows', '{"set local client_connection_check_interval = ''1s''","set local pg_textsearch.memtable_cache_enabled = off","set local hnsw.ef_search = 400","set local hnsw.iterative_scan = relaxed_order","set local plan_cache_mode = force_custom_plan","set local hnsw.ef_search = 400","set local enable_sort = on"}', $copysql$/* meaning rows comment */
with q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace('how the copy is measured', '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         'how'::text as term, '{}'::text[] as own_keys,
         ''::text as status_filter, ''::text as author_filter, NULL::timestamptz as updated_since,
         '{"person":null,"session":null,"open":true,"all":true,"sees":[],"private":false,"lists":[]}'::jsonb as viewer, %3$L::text as projects),
meaning_comment_candidates as (
  select c.issue_key, c.artifact_id, c.anchor, c.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, c.created_at) as updated_at, coalesce(v.distance, (select c.embedding <=> %1$L::vector::halfvec(1536) from meaning_vectors c
           where c.project_key = v.project_key and c.project_key = any(%9$L::text[]) and c.kind = 'comment_block' and c.id = v.id)) as distance, v.n
    from unnest(%5$L::text[], %6$L::text[], %7$L::text[], %8$L::float8[]) with ordinality as v(project_key, id, owner_id, distance, n)
    join lateral (select * from comments c where c.id = (case when v.owner_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.owner_id)::uuid end) limit 1) c on true
    left join lateral (select * from issues i where i.key = c.issue_key limit 1) i on true
    left join lateral (select * from artifacts a where a.id = c.artifact_id limit 1) a on true
    left join lateral (select * from projects p where p.key = a.project_key limit 1) p on true
    join lateral (select e.id, e.covers from embeddings e
                   where e.kind = 'comment_block' and e.id = v.id and e.embedding is not null and e.model = %2$L
                     and (nullif(e.embedded_hash = e.content_hash, false) is not null)
                   limit 1) e on true, q
   where true
     and c.deleted_at is null and (nullif(not ((c.author->>'kind' = 'system' and c.author->>'id' = 'parent-status-rule') is true), false) is not null)
     and (nullif(coalesce(i.project_key, p.key) = v.project_key, false) is not null)
     and (true or NULL::jsonb is null)
     and (true or NULL::jsonb is null)
     and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, p.key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(i.project_key, p.key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party not like 'session:%%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(c.edited_at, c.created_at) >= q.updated_since)
),
meaning_comment as (
  select distinct on (meaning_comment_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_comment_candidates where 1 - distance >= 0.25
   order by meaning_comment_candidates.id, r desc, window_id
),
meaning_arms_unread as (select true, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text, NULL::text)
select true, jsonb_build_object('passed', (select jsonb_agg(jsonb_build_array(n, distance)) from meaning_comment_candidates),
  'shown', (select jsonb_agg(to_jsonb(a)) from meaning_comment a(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)))::text$copysql$);
create temp table copy_runs (kind text, name text, n int, part int, ms float8, planning float8, execution float8, answer int, plan jsonb);

create function pg_temp.copy_run(of_kind text, of_name text, v copy_vectors, part int, projects text[], ids text[], owners text[], distances float8[]) returns text
language plpgsql as $run$
declare
  s copy_statements;
  setting text;
  body text;
  flag boolean;
  found_rows text;
  started timestamptz;
  took float8;
  plan json;
begin
  select * into strict s from copy_statements c where c.kind = of_kind and c.name = of_name;
  foreach setting in array s.settings loop
    execute setting;
  end loop;
  body := format(s.body, v.vector, v.model, v.project, v.bits, projects, ids, owners, distances, array[v.project]);
  execute body into flag, found_rows;
  started := clock_timestamp();
  execute body into flag, found_rows;
  took := 1000 * extract(epoch from clock_timestamp() - started);
  execute 'explain (analyze, buffers, timing off, format json) ' || body into plan;
  insert into copy_runs values (of_kind, of_name, v.n, part, took, (plan->0->>'Planning Time')::float8, (plan->0->>'Execution Time')::float8, length(found_rows), plan::jsonb);
  return found_rows;
end
$run$;

do $measure$
declare
  v copy_vectors;
  of_kind text;
  walked text;
  p record;
begin
  for v in select * from copy_vectors order by n loop
    foreach of_kind in array array['comment', 'document'] loop
      if exists (select 1 from copy_statements s where s.kind = of_kind and s.name = 'walk') then
        perform pg_temp.copy_run(of_kind, 'walk', v, 0, null, null, null, null);
      end if;
      walked := pg_temp.copy_run(of_kind, 'untested walk', v, 0, null, null, null, null);
      for p in
        select i / 350 as part, array_agg(project order by i) as projects, array_agg(id order by i) as ids, array_agg(owner order by i) as owners,
               array_agg(null::float8) as distances
          from (select r->>'meaning_project' as project, r->>'meaning_id' as id, r->>'meaning_owner' as owner,
                       row_number() over (order by (r->>'meaning_distance')::float8, r->>'meaning_id') - 1 as i
                  from jsonb_array_elements(walked::jsonb) r) x
         where i < 1073741824
         group by i / 350 order by 1
      loop
        perform pg_temp.copy_run(of_kind, 'rows', v, p.part::int, p.projects, p.ids, p.owners, p.distances);
      end loop;
    end loop;
  end loop;
end
$measure$;

\echo
\echo 'as-it-is: each statement, ms (run once before, then timed; planning and execution are from a further run under EXPLAIN)'
select kind, name, count(*) as runs, round(avg(ms)::numeric, 1) as mean, round((percentile_cont(0.5) within group (order by ms))::numeric, 1) as median,
       round((percentile_cont(0.95) within group (order by ms))::numeric, 1) as p95, round(avg(planning)::numeric, 1) as planning, round(avg(execution)::numeric, 1) as execution
  from copy_runs group by kind, name order by kind, name desc;
\echo 'as-it-is: each search, ms: all parts of the rows of one search together'
select kind, name, count(*) as searches, round(avg(parts), 1) as parts, round(avg(ms)::numeric, 1) as mean, round((percentile_cont(0.5) within group (order by ms))::numeric, 1) as median,
       round((percentile_cont(0.95) within group (order by ms))::numeric, 1) as p95
  from (select kind, name, n, count(*) as parts, sum(ms) as ms from copy_runs group by kind, name, n) s group by kind, name order by kind, name desc;
\echo 'as-it-is: the nodes of each plan, means of one run'
with recursive nodes as (
  select kind, name, n, part, plan->0->'Plan' as node, array[1::bigint] as path from copy_runs
  union all
  select o.kind, o.name, o.n, o.part, c.node, o.path || c.place
    from nodes o cross join lateral jsonb_array_elements(o.node->'Plans') with ordinality c(node, place)
)
select kind, name, repeat('  ', cardinality(path) - 1) || (node->>'Node Type') as node,
       coalesce(node->>'Index Name', node->>'Relation Name', node->>'CTE Name', node->>'Subplan Name', '') as reads,
       count(*) as runs, round(avg((node->>'Actual Rows')::numeric * (node->>'Actual Loops')::numeric), 1) as rows,
       round(avg((node->>'Actual Loops')::numeric), 1) as loops,
       round(avg((node->>'Shared Hit Blocks')::numeric), 1) as pages_in_memory, round(avg((node->>'Shared Read Blocks')::numeric), 1) as pages_read
  from nodes group by kind, name, path, 3, 4 order by kind, name desc, path;
