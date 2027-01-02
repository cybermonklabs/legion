
with events as not materialized (select * from public.events where created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
issues as not materialized (select i.key as key,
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
asks as not materialized (select a.id as id,
		a.issue_key as issue_key,
		a.author as author,
		coalesce(s.payload->>'question', '') as question,
		(case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end) as options,
		coalesce((s.payload->>'multiple')::boolean, false) as multiple,
		coalesce(s.payload->>'urgency', 'med') as urgency,
		nullif(s.payload->'anchor', 'null'::jsonb) as anchor,
		coalesce(s.payload->>'state', 'open') as state,
		case when a.node_kind is null or coalesce(s.payload->>'state', 'open') = 'answered' then nullif(s.payload->'answer', 'null'::jsonb) end as answer,
		a.created_at as created_at,
		case when a.node_kind is null or coalesce(s.payload->>'state', 'open') = 'resolved' then nullif(s.payload->'resolution', 'null'::jsonb) end as resolution,
		a.artifact_id as artifact_id,
		(s.payload->>'edited_at')::timestamptz as edited_at,
		a.kind as kind,
		nullif(s.payload->'approval', 'null'::jsonb) as approval,
		s.payload->>'block_id' as block_id,
		coalesce((s.payload->'block_artifact'->>'id')::uuid, a.block_artifact_id) as block_artifact_id,
		public.search_vector('', public.search_text(coalesce(s.payload->>'question', '') || ' ' || public.ask_search_suffix((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end), nullif(s.payload->'answer', 'null'::jsonb)))) as search,
		case when a.kind = 'approval' then (
			select (r.payload->>'id')::uuid
			from (
				select ev.id from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
				where ev.type = 'ask.handed_back' and ev.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
				order by ev.id desc limit 1
			) h
			cross join lateral (
				select ce.payload from public.comments c
				cross join lateral (select ce.id, ce.created_at, ce.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered')
			offset 0) ce
					order by ce.id limit 1) ce
				where c.ask_id = a.id and ce.id < h.id
				order by ce.id desc limit 1
			) r
		) end as handed_back_reply_id,
		a.written_version as written_version,
		s.payload->>'asked_of' as asked_of,
		s.payload->>'asked_of_by' as asked_of_by,
		(s.payload->>'asked_of_at')::timestamptz as asked_of_at,
		null::text as node_kind,
		null::text as node_address,
		a.project_key,
		a.turn as turn
	from public.asks a
	cross join lateral (
		select ev.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		order by ev.id desc limit 1
	) s),
comments as not materialized (select c.id as id,
		c.issue_key as issue_key,
		c.author as author,
		b.body as body,
		nullif(p.payload->'anchor', 'null'::jsonb) as anchor,
		c.reply_to as reply_to,
		coalesce((p.payload->>'resolved')::boolean, false) as resolved,
		case when c.deleted_at is null then nullif(p.payload->'suggestion', 'null'::jsonb) end as suggestion,
		c.created_at as created_at,
		c.ask_id as ask_id,
		c.artifact_id as artifact_id,
		public.search_vector('', public.search_text(b.body)) as search,
		nullif(p.payload->'resolved_by', 'null'::jsonb) as resolved_by,
		(p.payload->>'resolved_at')::timestamptz as resolved_at,
		(p.payload->>'edited_at')::timestamptz as edited_at,
		c.turn as turn,
		c.written_version as written_version,
		c.replies_to_block as replies_to_block,
		c.answers as answers,
		c.node_kind as node_kind,
		c.node_address as node_address,
		c.deleted_at as deleted_at,
		c.deleted_by as deleted_by,
		c.replies_to_quote as replies_to_quote,
		c.replies_to_occurrence as replies_to_occurrence,
		c.project_key,
		c.direct_session_id as direct_session_id,
		c.broadcast_id as broadcast_id,
		c.broadcast_position as broadcast_position,
		c.owner, c.parties, c.target_project_keys, c.target_owner_required, c.target_parties,
		c.copied_project_keys, c.copied_owner_required, c.copied_parties,
		c.writer_project, c.writer_person, c.writer_recorded, c.writer_decides, c.writer_project_known, c.writer_origin,
		c.recipient_project, c.recipient_person, c.recipient_decided
	from public.comments c
	cross join lateral (
		select from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered')
			offset 0) r
		where r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		limit 1
	) created
	cross join lateral (
		select r.id, r.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		order by r.id desc limit 1
	) p
	left join lateral (select r.id, r.created_at from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.type in ('comment.edited', 'comment.deleted') and r.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz
		order by r.id limit 1) f on true
	cross join lateral (select case
			when c.deleted_at is not null then ''
			when f.id is null then c.body
			when f.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) then coalesce((
				select h.body from public.post_body_history h
				where h.comment_id = c.id
				order by h.edited_at, h.id
				offset (select count(*) from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.type in ('comment.edited', 'comment.deleted') and r.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) and r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) limit 1), '')
			when coalesce((p.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(p.payload->>'body', '')
		end as body) b),
messages as not materialized (select m.id as id,
		m.issue_key as issue_key,
		m.author as author,
		b.body as body,
		m.created_at as created_at,
		public.search_vector('', public.search_text(b.body)) as search,
		m.in_reply_to as in_reply_to,
		m.target as target,
		m.broadcast_id as broadcast_id,
		m.broadcast_position as broadcast_position,
		m.replies_to_block as replies_to_block,
		(p.payload->>'edited_at')::timestamptz as edited_at,
		m.deleted_at as deleted_at,
		m.deleted_by as deleted_by,
		m.replies_to_quote as replies_to_quote,
		m.replies_to_occurrence as replies_to_occurrence,
		m.project_key, m.owner, m.parties, m.target_project_keys,
		m.target_owner_required, m.target_parties,
		m.copied_project_keys, m.copied_owner_required, m.copied_parties,
		m.writer_project, m.writer_person, m.writer_recorded, m.writer_decides,
		m.writer_project_known, m.writer_origin, m.recipient_project,
		m.recipient_person, m.recipient_decided
	from public.messages m
	left join lateral (
		select r.id, r.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = m.id::text and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
			offset 0) r
		where r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
		order by r.id desc limit 1
	) p on true
	left join lateral (select r.id, r.created_at from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = m.id::text and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
			offset 0) r
		where r.type in ('message.edited', 'message.deleted') and r.created_at > '2026-11-15T07:01:28.123456Z'::timestamptz
		order by r.id limit 1) f on true
	cross join lateral (select case
			when m.deleted_at is not null then ''
			when f.id is null then m.body
			when f.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) then coalesce((
				select h.body from public.post_body_history h
				where h.message_id = m.id
				order by h.edited_at, h.id
				offset (select count(*) from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = m.id::text and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
			offset 0) r
		where r.type in ('message.edited', 'message.deleted') and r.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) and r.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) limit 1), '')
			when coalesce((p.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(p.payload->>'body', '')
		end as body) b
	where m.created_at <= '2026-11-15T07:01:28.123456Z'::timestamptz),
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
text_versions as not materialized (select v.kind, v.id, v.issue_key, v.project_key, v.event_id, v.event_seq, v.started_at, v.body,
        v.spec_artifact_id, v.spec_version,
        case when v.kind = 'issue' and v.spec_version is not null and v.ended_at < 'infinity'
                  and (select s.spec_vector from public.search_text_versions_spec s
                        where s.id = v.id and s.event_seq = v.event_seq
                          and s.fill_token = (select f.token from public.search_text_versions_fill f where f.id = 1)) = 'version'
             then coalesce(ts_filter(v.search, '{a}') || setweight((select artifact_version_search(a.search) from public.artifact_versions a
                                            where a.artifact_id = v.spec_artifact_id and a.number = v.spec_version), 'C'), v.search)
             else v.search
        end as search,
        case v.kind
          when 'comment' then (select c.deleted_at from public.comments c
                                where c.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
          when 'message' then (select m.deleted_at from public.messages m
                                where m.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
        end as deleted_at,
        v.search as match_search
   from public.search_text_versions v
  where v.started_at <= '2026-11-15T07:01:28.123456Z'::timestamptz
    and v.ended_at > '2026-11-15T07:01:28.123456Z'::timestamptz),
text_matched as materialized (
  select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.issue_key, v.project_key, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) <> 'T' and v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery and false
             and ($2 = '' or v.issue_key is null or v.project_key = $2)
          offset 0) v, q
   where v.search @@ q.tsq
  union all
  select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.issue_key, v.project_key, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) = 'T' and false
             and ($2 = '' or v.issue_key is null or v.project_key = $2)
          offset 0) v, q
   where v.search @@ q.tsq
),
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
),
text_standing as materialized (
  select v.kind, v.id, v.issue_key, null::timestamptz as created_at, v.r
    from text_matched v
   where v.kind = 'comment' and (case when v.issue_key is not null then ($2 = '' or v.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null)
       else exists (
         select from public.comments owned_post
         left join public.issues owned_issue on owned_issue.key = owned_post.issue_key
         left join public.artifacts owned_file on owned_file.id = owned_post.artifact_id
          where owned_post.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end)
            and ($2 = '' or coalesce(owned_issue.project_key, owned_file.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(owned_issue.project_key, owned_file.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(owned_issue.project_key, owned_file.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ((select q.viewer from q)::jsonb->>'session')) and ('reader:session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false) and (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(own, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), (select q.viewer from q)::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false), false) is not null)
          offset 0) end)
     and (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) is not null
     and not exists (select from public.comments d where d.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) and d.deleted_at is not null)
  union all
  select v.kind, v.id, v.issue_key, null::timestamptz as created_at, v.r
    from text_matched v
   where v.kind = 'ask' and (case when v.issue_key is not null then ($2 = '' or v.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null)
       else exists (
         select from (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from public.asks a) owned_post
         left join public.issues owned_issue on owned_issue.key = owned_post.issue_key
         left join public.artifacts owned_file on owned_file.id = coalesce(owned_post.artifact_id, owned_post.block_artifact_id)
          where owned_post.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end)
            and ($2 = '' or coalesce(owned_issue.project_key, owned_file.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(owned_issue.project_key, owned_file.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(owned_issue.project_key, owned_file.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ((select q.viewer from q)::jsonb->>'session')) and ('reader:session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false) and (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(own, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), (select q.viewer from q)::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false), false) is not null)
          offset 0) end)
     and (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) is not null
  union all
  select v.kind, v.id, v.issue_key, null::timestamptz as created_at, v.r
    from text_matched v
   where v.kind = 'message' and ($2 = '' or v.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null)
     and (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) is not null
     and not exists (select from public.messages d where d.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) and d.deleted_at is not null)
  union all
  select v.kind, v.id, v.id, null::timestamptz, v.r
    from text_matched v
   where v.kind = 'issue' and not (v.id = any((select q.own_keys from q)::text[]))
     and (case when exists (select from public.issues standing_issue
                             where standing_issue.key = v.id and ($2 = '' or standing_issue.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (standing_issue.project_key)), false), false) is not null))
          then exists (select from events state_event
                        where state_event.issue_key = v.id and state_event.type in ('issue.created', 'issue.updated', 'issue.closed'))
          else false end)
  union all
  select 'document', d.id::text, d.issue_key, d.created_at, d.r from document_matched d
),
text_bounds as materialized (
  select 'comment' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'comment' order by w.r desc offset 0) s
              where /* visibility predicate: comment */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($9::jsonb -> 'author')->>'kind', 'id', case when ($9::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($9::jsonb -> 'author')->>'id') else ($9::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'comment' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $3) top) as r
  union all
  select 'ask' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'ask' order by w.r desc offset 0) s
              where /* visibility predicate: ask */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($9::jsonb -> 'author')->>'kind', 'id', case when ($9::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($9::jsonb -> 'author')->>'id') else ($9::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $3) top) as r
  union all
  select 'message' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'message' order by w.r desc offset 0) s
              where /* visibility predicate: message */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($9::jsonb -> 'author')->>'kind', 'id', case when ($9::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($9::jsonb -> 'author')->>'id') else ($9::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $3) top) as r
  union all
  select 'issue' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'issue' order by w.r desc offset 0) s
              where /* visibility predicate: issue */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($9::jsonb -> 'author')->>'kind', 'id', case when ($9::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($9::jsonb -> 'author')->>'id') else ($9::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $3) top) as r
  union all
  select 'document' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'document' order by w.r desc offset 0) s
              where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then (case when visible_node.kind = 'interaction' and visible_node.attributes->>'source' = 'going_runs' then coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($9::jsonb -> 'author')->>'kind', 'id', case when ($9::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($9::jsonb -> 'author')->>'id') else ($9::jsonb -> 'author')->>'id' end), false) and coalesce($9::jsonb @> '{"person_scope":true}'::jsonb, false) else coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($9::jsonb - 'author'::text - 'person_scope'::text), false) end) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($9::jsonb -> 'author')->>'kind', 'id', case when ($9::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($9::jsonb -> 'author')->>'id') else ($9::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case 'artifact'::text when 'lens_block' then 'block' else 'artifact'::text end) and visible_node.id = case 'artifact'::text when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = s.id) else s.id end), true))
              order by s.r desc limit $3) top) as r
),
text_visible as materialized (
  select w.kind, w.id, w.issue_key, w.created_at, w.r, b.r as bound
    from (select w.*, /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then (case when visible_node.kind = 'interaction' and visible_node.attributes->>'source' = 'going_runs' then coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($9::jsonb -> 'author')->>'kind', 'id', case when ($9::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($9::jsonb -> 'author')->>'id') else ($9::jsonb -> 'author')->>'id' end), false) and coalesce($9::jsonb @> '{"person_scope":true}'::jsonb, false) else coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($9::jsonb - 'author'::text - 'person_scope'::text), false) end) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($9::jsonb -> 'author')->>'kind', 'id', case when ($9::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($9::jsonb -> 'author')->>'id') else ($9::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case case w.kind when 'document' then 'artifact' else w.kind end when 'lens_block' then 'block' else case w.kind when 'document' then 'artifact' else w.kind end end) and visible_node.id = case case w.kind when 'document' then 'artifact' else w.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = w.id) else w.id end), true)) as visible
            from text_standing w offset 0) w
    join text_bounds b on b.kind = w.kind
   where w.visible
),
text_overfull as materialized (
  select v.kind from text_visible v where v.r >= v.bound group by v.kind having count(*) > $3
),
text_tied as materialized (
  select t.kind, t.id,
         row_number() over (partition by t.kind order by coalesce(i.updated_at, t.created_at, case t.kind when 'comment' then (select post.created_at from public.comments post where post.id = (case when t.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) when 'ask' then (select post.created_at from (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.created_at) as created_at
		from public.asks a) post where post.id = (case when t.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) when 'message' then (select post.created_at from public.messages post where post.id = (case when t.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) end) desc, t.id) as place
    from (
      select t.issue_key, array_agg(t.kind) as kinds, array_agg(t.id) as ids, array_agg(t.created_at) as created
        from (select t.kind, t.id, t.created_at, coalesce(t.issue_key, case t.kind when 'comment' then (select post.issue_key from public.comments post where post.id = (case when t.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) when 'ask' then (select post.issue_key from (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.created_at) as created_at
		from public.asks a) post where post.id = (case when t.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) when 'message' then (select post.issue_key from public.messages post where post.id = (case when t.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (t.id)::uuid end)) end) as issue_key
                from text_visible t
               where t.r = t.bound and t.kind in (select o.kind from text_overfull o)) t
       group by t.issue_key
    ) of_issue
    left join lateral (
      select i.updated_at
        from public.issues present_issue
		cross join lateral (select (present_issue.updated_at <= '2026-11-15T07:01:28.123456Z'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i
       where present_issue.key = of_issue.issue_key
    ) i on true
    cross join lateral unnest(of_issue.kinds, of_issue.ids, of_issue.created) as t(kind, id, created_at)
   where i.updated_at is not null or t.kind not in ('issue', 'message')
),
text_kept as materialized (
  select v.kind, v.id, v.r
    from text_visible v
   where v.r > v.bound or v.r = v.bound and v.kind not in (select o.kind from text_overfull o)
  union all
  select t.kind, t.id, b.r
    from text_tied t join text_bounds b on b.kind = t.kind
   where t.place <= $3
)
select (select coalesce(json_agg(w), '[]') from text_kept w),
       (select coalesce(json_agg(b), '[]') from text_bounds b where b.r is not null),
       (select coalesce(json_agg(d), '[]') from document_matched d where d.id::text in (select w.id from text_kept w where w.kind = 'document')),
       (select coalesce(json_agg(o), '[]') from (
          select rest.kind, string_agg(rest.id, ' ') as ids
            from (select v.kind, v.id from text_visible v where v.r < v.bound
                  union all
                  select t.kind, t.id from text_tied t where t.place > $3) rest
           group by rest.kind) o)
