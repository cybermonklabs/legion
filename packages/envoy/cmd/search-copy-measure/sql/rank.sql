
with q as (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         $4::text as term, $9::text[] as own_keys,
         $10::text as status_filter, $11::text as author_filter, $12::timestamptz as updated_since,
         $14::jsonb as viewer, $2::text as projects),
keyword_top as (
  select t.list, t.kind, t.id, t.written_at,
         -(row_number() over (partition by t.list order by t.at))::float8 as r
    from unnest($19::text[], $20::text[], $21::text[], $22::timestamptz[]) with ordinality as t(list, kind, id, written_at, at)
),
placement as (
  select $23::boolean as add_issue
),
kinds as (select * from (
  select 'issue' as kind, b.list as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, b.r, i.created_by as issue_author
    from keyword_top b join issues i on i.key = b.id, q
   where b.kind = 'issue' and not (i.key = any(q.own_keys))
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, coalesce((select b.r from keyword_top b where b.list = 'keyword' and b.kind = 'issue' and b.id = i.key), 0), i.created_by
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
     and (not (position('"' in $1) > 0 or position('!' in q.tsq::text) > 0 or position(' | ' in q.tsq::text) > 0)
          or exists (select from search_items s where s.kind = 'issue' and s.id = i.key and s.search @@ q.tsq))
  union all

  select 'document' as kind, b.list, a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, b.written_at),
         false, b.r, i.created_by
    from keyword_top b
    cross join lateral (select (case when pg_input_is_valid(b.id, 'uuid') then (b.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
   where b.kind = 'document' and (a.kind = 'doc' or a.kind = 'file')
  union all
  select 'comment' as kind, b.list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, b.r, i.created_by
    from keyword_top b
    cross join lateral (select (case when pg_input_is_valid(b.id, 'uuid') then (b.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key
   where b.kind = 'comment'
     -- A second check of the one in the read (searchBM25OwnerFilter), at no cost on the comment row this arm joined.
     and c.deleted_at is null
  union all
  select 'ask' as kind, b.list, k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end)), k.id::text, case when exists (select 1 from (select k.block_artifact_id as artifact_id, k.block_id as block_id offset 0) d_key join document_blocks d on d.artifact_id = d_key.artifact_id and d.block_id = d_key.block_id) then k.block_id end,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, b.r, i.created_by
    from keyword_top b
    cross join lateral (select (case when pg_input_is_valid(b.id, 'uuid') then (b.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id,
			(a.block_id) as block_id,
			(a.anchor) as anchor,
			(a.created_at) as created_at
		from asks a) k on k.id = k_key.id
    left join issues i on i.key = k.issue_key
    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
    left join artifacts a on a.id = a_key.id
    left join projects p on p.key = a.project_key
   where b.kind = 'ask'
) arms where not (kind in ('issue', 'document', 'comment', 'ask')) and (true or $13::jsonb is null)
),
ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
page_inputs as (
  select $3::integer as page_limit, $5::text as headline_options, $6::bigint as page_offset,
         $15::boolean as origins, $16::timestamptz as cut,
         $24::bigint as matched
),
fused_lists as (
  select kind, id, bool_or(own) as own_lead,
         case when bool_or(own)
              then 1 + 1.0 / (1 + coalesce(array_position((select own_keys from q), id), cardinality((select own_keys from q))))
              else sum(1.0 / ($8 + place)) end as score
    from (select kind, id, list, own,
                 row_number() over (partition by list order by r desc, updated_at desc, kind, id) as place
            from (select kind, id, list, bool_or(own) as own, max(r) as r, max(updated_at) as updated_at
                    from legs group by kind, id, list) per_list) placed
   group by kind, id
),
documents_best as (
  select distinct on (l.issue_key) l.issue_key, d.id as document_id, d.score,
         l.issue_title, l.issue_status, l.issue_author, l.updated_at
    from fused_lists d
    join (select distinct on (id) id, issue_key, issue_title, issue_status, issue_author, updated_at
            from legs where kind = 'document' order by id) l on l.id = d.id
   where d.kind = 'document' and l.issue_key is not null
   order by l.issue_key, d.score desc, l.id
),
fused as (
  select f.kind, f.id, f.own_lead,
         case when f.kind = 'issue'
              then greatest(f.score, coalesce(b.score + 1e-09, 0))
              else f.score end as score,
         case when f.kind = 'issue' then b.document_id end as passage_id,
         case when f.kind = 'issue' and b.score + 1e-09 >= f.score then b.score end as passage_score
    from fused_lists f
    left join documents_best b on f.kind = 'issue' and b.issue_key = f.id
  union all
  select 'issue', b.issue_key, false, b.score + 1e-09, b.document_id, b.score
    from documents_best b, q
   where not exists (select 1 from fused_lists f where f.kind = 'issue' and f.id = b.issue_key)
     and (select add_issue from placement)
     and (q.status_filter = '' or b.issue_status = q.status_filter)
     and (q.author_filter = '' or b.issue_author->>'id' = q.author_filter)
     and (q.updated_since is null or b.updated_at >= q.updated_since)
),
legs_unique as (
  (select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
          issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
     from legs
    order by kind, id, (window_id is null), r desc)
  union all
  select 'issue' as kind, b.issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id,
         b.issue_key as id, null::text as block_id, null::text[] as covers,
         b.issue_title, b.issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, b.updated_at
    from documents_best b
    join fused f on f.kind = 'issue' and f.id = b.issue_key
   where not exists (select 1 from fused_lists l where l.kind = 'issue' and l.id = b.issue_key)
),
ranked_keys as (
  select l.kind, l.id, l.block_id, l.covers, l.updated_at, f.score, f.own_lead, f.passage_id, f.passage_score,
         exists (select from fused_lists listed where listed.kind = f.kind and listed.id = f.id) as listed
    from legs_unique l join fused f using (kind, id)
),
placed_keys as (
  select f.*, row_number() over (order by coalesce(f.passage_score, f.score) desc, case when f.own_lead then f.id end, f.updated_at desc, case when f.passage_score is not null then f.passage_id else f.id end, f.passage_score is null) as place,
         listed and not exists (select from search_items s where s.kind = f.kind and s.id = f.id and ((numnode(plainto_tsquery('english', $17)) > 0 and s.search @@ replace(plainto_tsquery('english', $17)::text, ' & ', ' | ')::tsquery
          or numnode(plainto_tsquery('english', $17)) = 0 and $18 <> '' and s.search @@ $18::tsquery) and ($18 = '' or s.search @@ $18::tsquery) or (s.kind = 'comment' and ((not (coalesce(($14::jsonb->>'all')::boolean, false) or coalesce(($14::jsonb->>'open')::boolean, false) and not coalesce(($14::jsonb->>'private')::boolean, false))) and ((s.author->>'kind' = 'system' and s.author->>'id' = 'parent-status-rule') is true)))) offset 0) as unmatched,
         false as labeled
    from ranked_keys f
)
select coalesce(jsonb_agg(jsonb_build_object('kind', k.kind, 'id', k.id, 'score', k.score, 'passage_id', k.passage_id, 'block_id', k.block_id, 'covers', k.covers, 'place', k.place, 'own_lead', k.own_lead, 'passage_score', k.passage_score, 'updated_at', k.updated_at, 'unmatched', k.unmatched, 'labeled', k.labeled) order by k.place), '[]'::jsonb) as keys
  from placed_keys k