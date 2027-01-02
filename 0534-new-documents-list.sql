
with projects as not materialized (select p.key as key,
		p.name as name,
		p.next_number - (
			select count(*) from public.events e
			where e.type = 'issue.created' and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz and e.payload->>'project' = p.key
		)::integer as next_number,
		p.created_at as created_at,
		coalesce((select e.seq from public.events e where e.project_key = p.key and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
			order by e.seq desc limit 1), 0) as last_seq,
		coalesce(
			(select e.payload->>'assignee' from public.events e
				where e.project_key = p.key and e.type in ('settings.project_default_assignee.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1),
			case when '2026-11-15T07:01:28.123456Z'::timestamptz >= '2026-11-15T07:01:28Z'::timestamptz and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('settings.project_default_assignee.updated') and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz)
			then p.default_assignee end) as default_assignee,
		coalesce(
			(select array(select jsonb_array_elements_text((case jsonb_typeof(e.payload->'gated_steps') when 'array' then e.payload->'gated_steps' else '[]'::jsonb end))) from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz)
			then p.gated_steps else '{}'::text[] end) as gated_steps,
		p.owner as owner,
		p.visibility as visibility,
		p.slack_channels as slack_channels,
		p.slack_channels_changed_at as slack_channels_changed_at,
		case
			when exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
					and e.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230))
			then (select e.payload->>'default_repo' from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
					and e.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230)
				order by e.seq desc limit 1)
			when '2026-11-15T07:01:28.123456Z'::timestamptz >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230) and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz)
			then p.default_repo
			else null::text
		end as default_repo,
		coalesce(
			(select coalesce((e.payload->>'proven_sessions')::boolean, false) from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz)
			then p.proven_sessions else false end) as proven_sessions
	from public.projects p
	where p.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
artifacts as not materialized (select a.id as id,
		a.issue_key as issue_key,
		a.slug as slug,
		coalesce((
			select r.payload->>'previous_name' from public.events r
			where r.type = 'artifact.renamed' and r.payload->'artifact'->>'id' = a.id::text
				and r.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz
			order by r.id limit 1), a.name) as name,
		a.kind as kind,
		a.is_primary as is_primary,
		a.created_by as created_by,
		a.created_at as created_at,
		a.project_key as project_key,
		a.ref_key as ref_key,
		coalesce((select e.seq from public.events e where e.artifact_id = a.id and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
			order by e.seq desc limit 1), 0) as last_seq,
		a.session_id as session_id,
		case
			when retirement.artifact_id is null then a.role
			when retirement.retired_at <= '2026-11-15T07:01:28.123456Z'::timestamptz then null
			else (select nullif(e.payload->>'role', '') from ((select * from public.events
				where issue_key = a.issue_key and type = 'document.retired' and payload->>'artifact_id' = a.id::text
				order by seq limit 1)
			union all
			(select * from public.events
				where a.issue_key is null and artifact_id = a.id and type = 'document.retired' and payload->>'artifact_id' = a.id::text
				order by seq limit 1)) e
				order by e.seq limit 1) end as role,
		a.subject_project, a.owner, a.parties,
		a.writer_project, a.writer_person, a.writer_recorded, a.writer_decides,
		a.writer_project_known, a.writer_origin, a.recipient_project
	from public.artifacts a
	left join public.artifact_retirements retirement on retirement.artifact_id = a.id
	where a.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		or (a.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz + interval '1 hour'
			and (select v.created_at from public.artifact_versions v where v.artifact_id = a.id and v.number = 1) <= '2026-11-15T07:01:28.123456Z'::timestamptz)),
artifact_deletions as not materialized (select d.artifact_id as artifact_id,
		case when mark.type = 'artifact.removed' then mark.created_at end as deleted_at,
		case when mark.type = 'artifact.removed' then mark.actor end as deleted_by,
		(select count(*) from public.events e where e.type = 'artifact.removed'
			and e.payload->'artifact'->>'id' = d.artifact_id::text and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) as delete_count,
		d.subject_project, d.owner, d.parties
	from public.artifact_deletions d
	cross join lateral (
		select e.type, e.created_at, e.actor from public.events e
		where e.payload->'artifact'->>'id' = d.artifact_id::text and e.type in ('artifact.removed', 'artifact.restored')
			and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		order by e.id desc limit 1) mark),
artifact_versions as not materialized (select * from public.artifact_versions where created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz), q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         $4::text as term, $5::text[] as own_keys,
         $6::text as status_filter, $7::text as author_filter, $8::timestamptz as updated_since,
         $10::jsonb as viewer, $2::text as projects),
document_matched as materialized (
  select a.id, a.issue_key, a.project_key, a.slug, a.name, v.created_at, ts_rank_cd(v.search, q.tsq, 32) as r
    from (
      with hits as materialized (
        select v.artifact_id, v.created_at, v.no, case when v.no is null then v.search end as search
          from (
          select v.artifact_id, v.created_at, v.no, v.search, a.kind, a.issue_key, a.created_by
            from (
              select v.artifact_id, v.created_at, case when v.words_version = v.number then v.words_no end as no, v.search
                from document_search v, q
               where querytree(q.tsq) <> 'T' and v.search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery and (case when v.number < 0 then (select count(*) from generate_series(1, v.number)) else 0 end) is not null and v.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
              union all
              select v.artifact_id, v.created_at, null::integer, v.search
                from document_search v, q
               where querytree(q.tsq) = 'T' and v.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
              offset 0) v
            join public.artifacts a on a.id = v.artifact_id
           where /* access test */ (nullif(a.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz + interval '1 hour' and a.project_key in (select p.key from projects p where ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)), false) is not null)
          offset 0) v, q
         where v.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = v.artifact_id and ad.deleted_at is not null)
      ), holders as materialized (
        select w.no
          from document_words w
         where w.word = any(array(
          select distinct replace(replace(found[1], '''''', ''''), '\\', '\')
            from q cross join lateral regexp_matches((
          select found[1]
            from q cross join lateral regexp_matches(querytree(q.tsq), '''(?:[^'']|'''')*''(?: <(?:-|[0-9]+)> ''(?:[^'']|'''')*'')+', 'g') found
           where regexp_replace(querytree(q.tsq), '''(?:[^'']|'''')*''', '', 'g') !~ '\|'
           order by regexp_count(found[1], ' <'), found[1] limit 1), '''((?:[^'']|'''')*)''', 'g') found))
           and w.no = any(array(select hits.no from hits where hits.no is not null))
         group by w.no
        having string_agg('''' || replace(replace(w.word, '\', '\\'), '''', '''''') || ''''
	         || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector @@ (
          select found[1]
            from q cross join lateral regexp_matches(querytree(q.tsq), '''(?:[^'']|'''')*''(?: <(?:-|[0-9]+)> ''(?:[^'']|'''')*'')+', 'g') found
           where regexp_replace(querytree(q.tsq), '''(?:[^'']|'''')*''', '', 'g') !~ '\|'
           order by regexp_count(found[1], ' <'), found[1] limit 1)::tsquery
      )
      select hits.artifact_id, hits.created_at, hits.search from hits where hits.no is null
      union all
      select any_value(r.artifact_id), any_value(r.created_at), string_agg('''' || replace(replace(r.word, '\', '\\'), '''', '''''') || ''''
	         || case when r.places = '' then '' else ':' || r.places end, ' ')::tsvector
        from (select hits.no, hits.artifact_id, hits.created_at, null::text as word, null::text as places
                from hits where hits.no is not null
              union all
              select w.no, null, null, w.word, w.places
                from document_words w
               where w.word = any(array(
          select distinct replace(replace(found[1], '''''', ''''), '\\', '\')
            from q cross join lateral regexp_matches(q.tsq::text, '''((?:[^'']|'''')*)''', 'g') found))
                 and w.no = any(case when (
          select found[1]
            from q cross join lateral regexp_matches(querytree(q.tsq), '''(?:[^'']|'''')*''(?: <(?:-|[0-9]+)> ''(?:[^'']|'''')*'')+', 'g') found
           where regexp_replace(querytree(q.tsq), '''(?:[^'']|'''')*''', '', 'g') !~ '\|'
           order by regexp_count(found[1], ' <'), found[1] limit 1) is null then array(select hits.no from hits where hits.no is not null)
                                     else array(select holders.no from holders) end)) r
       group by r.no) v
    join artifacts a on a.id = v.artifact_id, q
   where v.search @@ q.tsq
  union all
  select a.id, a.issue_key, a.project_key, a.slug, a.name, v.created_at, ts_rank_cd(v.search, q.tsq, 32) as r
    from q cross join document_search d
    join public.artifacts changed on changed.id = d.artifact_id
    join projects p on p.key = changed.project_key
    cross join lateral (select n.number, n.created_at, artifact_version_search(n.search) as search from artifact_versions n
                         where n.artifact_id = changed.id and (n.markdown is not null or exists (select from public.artifact_version_forms version_form where version_form.version_id = n.id and version_form.text_form is not null))
                         order by n.number desc limit 1) v
    cross join lateral (select x.* from artifacts x where x.id = changed.id and v.search @@ q.tsq offset 0) a
   where changed.kind = 'doc' and changed.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz + interval '1 hour'
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = changed.id and ad.deleted_at is not null)
     and d.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz and v.search @@ q.tsq and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)
  union all
  select a.id, a.issue_key, a.project_key, a.slug, a.name, v.created_at, ts_rank_cd(v.search, q.tsq, 32) as r
    from q cross join lateral (
      select n.artifact_id, n.number, n.created_at, n.markdown
        from unnest(array(select x.id from artifact_versions x where x.search is null and x.mime is null and (case when x.number < 0 then (select count(*) from generate_series(1, x.number)) else 0 end) is not null)) as waiting (id)
        join artifact_versions n on n.id = waiting.id
        join artifacts a on a.id = n.artifact_id
        join projects p on p.key = a.project_key
       where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
         and n.number = (select l.number from artifact_versions l
                          where l.artifact_id = n.artifact_id and (l.markdown is not null or exists (select from public.artifact_version_forms version_form where version_form.version_id = l.id and version_form.text_form is not null))
                          order by l.number desc limit 1)
         and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)
      offset 0) w
    cross join lateral (select w.created_at, document_version_words(case when w.markdown is not null then w.markdown else artifact_version_text(w.artifact_id, w.number) end) as search offset 0) v
    join artifacts a on a.id = w.artifact_id
   where v.search @@ q.tsq
)
select m.id, m.created_at, m.r from document_matched m order by m.r desc, m.created_at desc, m.id