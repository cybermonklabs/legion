
with issues as not materialized (select i.key as key,
		i.project_key as project_key,
		i.number as number,
		coalesce(s.payload->>'title', '') as title,
		coalesce(s.payload->>'status', 'triage') as status,
		array(select jsonb_array_elements_text((case jsonb_typeof(s.payload->'labels') when 'array' then s.payload->'labels' else '[]'::jsonb end))) as labels,
		s.payload->>'parent' as parent_key,
		s.payload->>'route' as route,
		i.created_by as created_by,
		i.created_at as created_at,
		greatest(
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
			(s.payload->>'updated_at')::timestamptz) as updated_at,
		(s.payload->>'closed_at')::timestamptz as closed_at,
		greatest(s.seq, (select max(e.seq) from public.events e
				where e.issue_key = i.key and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz)) as last_seq,
		public.issue_search_vector(i.key, coalesce(s.payload->>'title', ''), (
			select case when v.markdown is not null then v.markdown else artifact_version_text(v.artifact_id, v.number) end from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
			order by v.number desc limit 1)) as search,
		(coalesce(s.payload->>'rank', '') collate "C") as rank,
		(s.payload->>'priority')::smallint as priority,
		s.payload->>'assignee' as assignee,
		(select nullif(x.claim, 'null'::jsonb) from (
			select s.seq, s.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = i.key and e.type in ('issue.claimed', 'issue.released')
					and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1)
		) x order by x.seq desc limit 1)->'actor' as claimed_by,
		((select nullif(x.claim, 'null'::jsonb) from (
			select s.seq, s.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = i.key and e.type in ('issue.claimed', 'issue.released')
					and e.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by e.seq desc limit 1)
		) x order by x.seq desc limit 1)->>'at')::timestamptz as claimed_at,
		i.tasks_done as tasks_done,
		i.tasks_total as tasks_total,
		i.tasks_version as tasks_version,
		public.title_lexemes(coalesce(s.payload->>'title', '')) as title_lexemes,
		s.payload->>'repo' as repo,
		null::timestamptz as last_event_at,
		null::bigint as last_event_at_seq,
		(s.payload->>'due_date')::date as due_date
	from public.issues i
	cross join lateral (select e.seq, e.created_at, e.payload from public.events e
			where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed')
				and e.seq = (
					select sx.seq from public.events sx
					where sx.issue_key = i.key and sx.type in ('issue.created', 'issue.updated', 'issue.closed')
						and sx.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
					order by sx.seq desc limit 1)
			limit 1) s),
projects as not materialized (select p.key as key,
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
document_legs (kind, leg, issue_key, owner_id, artifact_id, id, block_id, body, covers, title, status, project, slug, name, updated_at, own_lead, r) as materialized (
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, a.project_key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ts_rank_cd(v.search, q.tsq, 32)
    from (
      with hits as materialized (
        select v.artifact_id, v.created_at, v.no, case when v.no is null then v.search end as search
          from (
          select v.artifact_id, v.created_at, v.no, v.search, a.kind, a.issue_key, a.created_by
            from (
              select v.artifact_id, v.created_at, case when v.words_version = v.number then v.words_no end as no, v.search
                from document_search v, q
               where querytree(q.tsq) <> 'T' and v.search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery and (case when v.number < 0 then (select count(*) from generate_series(1, v.number)) else 0 end) is not null and v.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz and (nullif(q.updated_since is null or v.created_at >= q.updated_since, false) is not null)
              union all
              select v.artifact_id, v.created_at, null::integer, v.search
                from document_search v, q
               where querytree(q.tsq) = 'T' and v.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz and (nullif(q.updated_since is null or v.created_at >= q.updated_since, false) is not null)
              offset 0) v
            join public.artifacts a on a.id = v.artifact_id
           where /* access test */ (nullif(a.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz + interval '1 hour' and a.project_key in (select p.key from projects p where ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)), false) is not null)
          offset 0) v, q
         where v.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = v.artifact_id and ad.deleted_at is not null)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = v.issue_key) = q.status_filter)
     and (q.author_filter = '' or v.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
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
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key, q
   where v.search @@ q.tsq
  union all
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, a.project_key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ts_rank_cd(v.search, q.tsq, 32)
    from q cross join document_search d
    join public.artifacts changed on changed.id = d.artifact_id
    join projects p on p.key = changed.project_key
    cross join lateral (select n.number, n.created_at, artifact_version_search(n.search) as search from artifact_versions n
                         where n.artifact_id = changed.id and (n.markdown is not null or exists (select from public.artifact_version_forms version_form where version_form.version_id = n.id and version_form.text_form is not null))
                         order by n.number desc limit 1) v
    cross join lateral (select x.* from artifacts x where x.id = changed.id and v.search @@ q.tsq offset 0) a
    left join lateral (select x.* from issues x where x.key = a.issue_key and v.search @@ q.tsq offset 0) i on true
   where changed.kind = 'doc' and changed.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz + interval '1 hour'
     and not exists (select 1 from artifact_deletions ad where ad.artifact_id = changed.id and ad.deleted_at is not null)
     and d.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz and v.search @@ q.tsq and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or changed.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
  union all
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, a.project_key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ts_rank_cd(v.search, q.tsq, 32)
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
    left join lateral (select x.* from issues x where x.key = a.issue_key and v.search @@ q.tsq offset 0) i on true
   where v.search @@ q.tsq
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
)
select m.id, m.updated_at, m.r from document_legs m order by m.r desc, m.updated_at desc, m.id