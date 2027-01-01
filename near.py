"""near.py <replay.json> <out dir> [db=z_fill_b] [only=36,37] [rounds=5] [passes=6] [cold=2] [skip=check,alone,five,cold,inner]

Reads the nearest texts of the ten searches by meaning at a past time in four forms, all in one database, and compares answers,
times, blocks and reads from disk.

  E   today's statement: every text by its vector of embeddings, which stands outside its row.
  C   the copy meaning_vectors.item_vector, half precision, in the row for messages, parts of asks and issues alone.
  D   C, where PostgreSQL may not walk an index row by row, so that it reads the pages of each partition ahead.
  F   the full vector in the row of a table of its own, for the same three kinds. No second distance.

The statement is the program's own at #17803, in its two parts, which run on two connections at once, as the program sends
them: the blocks of messages, and the issues with the parts of asks. The forms differ in the read of the nearest texts alone.
C and D take the first texts by half-precision distance, order them by the vectors of embeddings up to the distance below
which they hold every text, and test them in that order as today. Only where that gives too few texts do they run today's read,
for the texts behind them.

The lane "cold" drops the pages of the vector tables from the shared buffers before each search and counts what comes back:
pages, and requests, which are fewer where PostgreSQL reads several pages at once. It says what a disk does only on a server with
debug_io_direct = data; else the pages come from the memory of the system. It needs the extension pg_buffercache.

It needs DISPATCH_TEST_DATABASE_URL, whose database name it replaces, and psql, and form-c.sql run in that database before. It
makes the schema z_near there, and changes nothing else. It prints no word of a search: numbers, ids of searches and names of
tables and plan nodes.
Exit 0: every answer is the same in the four forms. Exit 1: one differs. Exit 2: it proves nothing.
"""
import collections, json, os, random, re, statistics as S, subprocess, sys, threading, time, urllib.parse as U

PARTS = {'messages': ('message',), 'others': ('ask', 'issue')}
SQL = {'messages': r'''
with events as not materialized (select * from public.events where created_at <= '@CUT@'::timestamptz),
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
				where e.issue_key = i.key and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '@CUT@'::timestamptz),
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '@CUT@'::timestamptz),
			(s.payload->>'updated_at')::timestamptz) as updated_at,
		(s.payload->>'closed_at')::timestamptz as closed_at,
		greatest(s.seq, (select max(e.seq) from public.events e
				where e.issue_key = i.key and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '@CUT@'::timestamptz)) as last_seq,
		public.issue_search_vector(i.key, coalesce(s.payload->>'title', ''), (
			select case when v.markdown is not null then v.markdown else artifact_version_text(v.artifact_id, v.number) end from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= '@CUT@'::timestamptz
			order by v.number desc limit 1)) as search,
		(coalesce(s.payload->>'rank', '') collate "C") as rank,
		(s.payload->>'priority')::smallint as priority,
		s.payload->>'assignee' as assignee,
		(select nullif(x.claim, 'null'::jsonb) from (
			select s.seq, s.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = i.key and e.type in ('issue.claimed', 'issue.released')
					and e.created_at <= '@CUT@'::timestamptz
				order by e.seq desc limit 1)
		) x order by x.seq desc limit 1)->'actor' as claimed_by,
		((select nullif(x.claim, 'null'::jsonb) from (
			select s.seq, s.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = i.key and e.type in ('issue.claimed', 'issue.released')
					and e.created_at <= '@CUT@'::timestamptz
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
						and sx.created_at <= '@CUT@'::timestamptz
					order by sx.seq desc limit 1)
			limit 1) s),
projects as not materialized (select p.key as key,
		p.name as name,
		p.next_number - (
			select count(*) from public.events e
			where e.type = 'issue.created' and e.created_at > '@CUT@'::timestamptz and e.payload->>'project' = p.key
		)::integer as next_number,
		p.created_at as created_at,
		coalesce((select e.seq from public.events e where e.project_key = p.key and e.created_at <= '@CUT@'::timestamptz
			order by e.seq desc limit 1), 0) as last_seq,
		coalesce(
			(select e.payload->>'assignee' from public.events e
				where e.project_key = p.key and e.type in ('settings.project_default_assignee.updated') and e.created_at <= '@CUT@'::timestamptz
				order by e.seq desc limit 1),
			case when '@CUT@'::timestamptz >= '2026-11-15T07:01:28Z'::timestamptz and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('settings.project_default_assignee.updated') and e.created_at > '@CUT@'::timestamptz)
			then p.default_assignee end) as default_assignee,
		coalesce(
			(select array(select jsonb_array_elements_text((case jsonb_typeof(e.payload->'gated_steps') when 'array' then e.payload->'gated_steps' else '[]'::jsonb end))) from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '@CUT@'::timestamptz
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '@CUT@'::timestamptz)
			then p.gated_steps else '{}'::text[] end) as gated_steps,
		p.owner as owner,
		p.visibility as visibility,
		p.slack_channels as slack_channels,
		p.slack_channels_changed_at as slack_channels_changed_at,
		case
			when exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '@CUT@'::timestamptz
					and e.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230))
			then (select e.payload->>'default_repo' from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '@CUT@'::timestamptz
					and e.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230)
				order by e.seq desc limit 1)
			when '@CUT@'::timestamptz >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230) and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '@CUT@'::timestamptz)
			then p.default_repo
			else null::text
		end as default_repo,
		coalesce(
			(select coalesce((e.payload->>'proven_sessions')::boolean, false) from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '@CUT@'::timestamptz
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '@CUT@'::timestamptz)
			then p.proven_sessions else false end) as proven_sessions
	from public.projects p
	where p.created_at <= '@CUT@'::timestamptz),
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
				where ev.type = 'ask.handed_back' and ev.created_at <= '@CUT@'::timestamptz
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
		where ev.created_at <= '@CUT@'::timestamptz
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
		c.broadcast_position as broadcast_position
	from public.comments c
	cross join lateral (
		select from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered')
			offset 0) r
		where r.created_at <= '@CUT@'::timestamptz
		limit 1
	) created
	cross join lateral (
		select r.id, r.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.created_at <= '@CUT@'::timestamptz
		order by r.id desc limit 1
	) p
	left join lateral (select r.id, r.created_at from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.type in ('comment.edited', 'comment.deleted') and r.created_at > '@CUT@'::timestamptz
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
		where r.type in ('comment.edited', 'comment.deleted') and r.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) and r.created_at <= '@CUT@'::timestamptz) limit 1), '')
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
		where r.created_at <= '@CUT@'::timestamptz
		order by r.id desc limit 1
	) p on true
	left join lateral (select r.id, r.created_at from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = m.id::text and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
			offset 0) r
		where r.type in ('message.edited', 'message.deleted') and r.created_at > '@CUT@'::timestamptz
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
		where r.type in ('message.edited', 'message.deleted') and r.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) and r.created_at <= '@CUT@'::timestamptz) limit 1), '')
			when coalesce((p.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(p.payload->>'body', '')
		end as body) b
	where m.created_at <= '@CUT@'::timestamptz),
artifacts as not materialized (select a.id as id,
		a.issue_key as issue_key,
		a.slug as slug,
		coalesce((
			select r.payload->>'previous_name' from public.events r
			where r.type = 'artifact.renamed' and r.payload->'artifact'->>'id' = a.id::text
				and r.created_at > '@CUT@'::timestamptz
			order by r.id limit 1), a.name) as name,
		a.kind as kind,
		a.is_primary as is_primary,
		a.created_by as created_by,
		a.created_at as created_at,
		a.project_key as project_key,
		a.ref_key as ref_key,
		coalesce((select e.seq from public.events e where e.artifact_id = a.id and e.created_at <= '@CUT@'::timestamptz
			order by e.seq desc limit 1), 0) as last_seq,
		a.session_id as session_id,
		case
			when retirement.artifact_id is null then a.role
			when retirement.retired_at <= '@CUT@'::timestamptz then null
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
	where a.created_at <= '@CUT@'::timestamptz
		or (a.created_at <= '@CUT@'::timestamptz + interval '1 hour'
			and (select v.created_at from public.artifact_versions v where v.artifact_id = a.id and v.number = 1) <= '@CUT@'::timestamptz)),
artifact_versions as not materialized (select * from public.artifact_versions where created_at <= '@CUT@'::timestamptz), q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         $4::text as term, $12::text[] as own_keys,
         $13::text as status_filter, $14::text as author_filter, $15::timestamptz as updated_since,
         $17::jsonb as viewer, $2::text as projects),
text_versions as not materialized (select v.kind, v.id, v.issue_key, v.project_key, v.event_id, v.event_seq, v.started_at, v.body,
        v.spec_artifact_id, v.spec_version,
        case when v.kind = 'issue'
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
  where v.started_at <= '@CUT@'::timestamptz
    and not exists (select from public.search_text_versions l
                     where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq
                       and l.started_at <= '@CUT@'::timestamptz)),
meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, e.id as item, e.distance,
                 case when e.id not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'issue' and /* visibility predicate: issue */item_node.visibility <> 'project'
                      and not /* visibility predicate: issue */((item_node.visibility <> 'author' or coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)) and true)) then (select jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)
                from (
                  with issue_row as materialized (
                    select i.key, i.title, i.status, i.updated_at, present_issue.title as present_title
                      from public.issues present_issue
		cross join lateral (select (present_issue.updated_at <= '@CUT@'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.project_key, present_issue.title, present_issue.status, present_issue.created_by, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.project_key, x.title, x.status, x.created_by, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i, q
                     where present_issue.key = e.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
                  )
                  select * from issue_row
                ) i
                join lateral (
                  select n.body, n.spec_artifact_id, n.spec_version from public.search_text_versions n
                   where n.kind = 'issue' and n.id = i.key and n.started_at <= '@CUT@'::timestamptz
                   order by n.event_seq desc limit 1
                ) v on v.body = i.present_title
                left join public.artifacts present_spec on present_spec.issue_key = i.key and present_spec.is_primary
               where v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)
                   limit 1) end as kept
            from public.search_texts_nearest('issue', $11, '@CUT@'::timestamptz, null, $9::vector) e
          offset 0
        ) tested
       where tested.kept is not null
       limit $7
    ) w
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, 1 - distance as r
    from meaning_issue_candidates where 1 - distance >= $10
),
meaning_ask_candidates as (
  with meaning_ask_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
                 case when true then (select entry.kept
                  from (select (
                select jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at)
                from (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id,
			(a.block_id) as block_id,
			(a.anchor) as anchor,
			(a.author) as author,
			(a.question) as question,
			(a.options) as options,
			(a.answer) as row_answer,
			(a.created_at) as created_at,
			(a.edited_at) as edited_at
		from public.asks a) k
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'ask' and n.id = k.id::text and n.started_at <= '@CUT@'::timestamptz
                   order by n.event_seq desc limit 1
                ) v
                  on v.body = k.question || ' ' || ask_search_suffix(k.options, k.row_answer), q
               where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) and ($2 = '' or coalesce((select present_issue.project_key from public.issues present_issue where present_issue.key = k.issue_key), (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from (
		select (a.id) as id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) b where b.id = k.id)))) = $2
                   or case when k.issue_key is not null then (select present_block.project_key from public.artifacts present_block where present_block.id = k.block_artifact_id) = $2 end) and /* access test */ (nullif((case when (k.issue_key is not null or (select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)) is null) then /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null) end), false) is not null) else /* project access: OwnedRowClause */ coalesce((case when (null::text) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (null::text)), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]) party
					where party not like 'session:%' and party not like 'reader:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ((select q.viewer from q)::jsonb->>'session')) and ('reader:session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), false)
					and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false) end), false) is not null)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '@CUT@'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = k.issue_key) = q.status_filter)
                 and (case when q.updated_since is null or k.created_at >= q.updated_since then true
                           when k.edited_at >= q.updated_since then (select x.edited_at from (
		select (a.id) as id,
			(a.edited_at) as edited_at
		from asks a) x where x.id = k.id) >= q.updated_since
                           else false end)
                 limit 1) as kept offset 0) entry, q
                 where case when entry.kept is null then false else (case when (entry.kept->>'issue_key') is null or $2 = '' then true
                       when (exists (select 1 from events state_event
                            where state_event.issue_key = (entry.kept->>'issue_key') and state_event.type in ('issue.created', 'issue.updated', 'issue.closed'))
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = (entry.kept->>'issue_key') and (present_issue.updated_at <= '@CUT@'::timestamptz))) then (select present_issue.project_key from public.issues present_issue where present_issue.key = (entry.kept->>'issue_key')) = $2
                       else (select (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from (
		select (a.id) as id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) b where b.id = k.id))) = $2 from (
		select (a.id) as id,
			(a.artifact_id) as artifact_id
		from public.asks a) k where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end))
                  end) end
                   limit 1) end as kept
            from public.search_texts_nearest('ask_part', $11, '@CUT@'::timestamptz, null, $9::vector) e
           where (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'ask' and /* visibility predicate: ask */item_node.visibility <> 'project'
                      and not /* visibility predicate: ask */((item_node.visibility <> 'author' or coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)) and true))
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
  ),
  meaning_ask_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_ask_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
		cross join lateral (select (present_issue.updated_at <= '@CUT@'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i
  )
  select w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_ask_walk w
    left join meaning_ask_issues i on i.key = w.kept->>'issue_key'
),
meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_ask_candidates where 1 - distance >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
meaning_message_candidates as (
  with meaning_message_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
                 case when true then (select entry.kept
                  from (select (
                select jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)
                from public.messages m
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'message' and n.id = m.id::text and n.started_at <= '@CUT@'::timestamptz
                   order by n.event_seq desc limit 1
                ) v on v.body = m.body, q
               where m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) and m.deleted_at is null and m.created_at <= '@CUT@'::timestamptz
                  and ($2 = '' or (select present_issue.project_key from public.issues present_issue where present_issue.key = m.issue_key) = $2) and /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null) end), false) is not null)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '@CUT@'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = m.issue_key) = q.status_filter)
                 and (case when q.updated_since is null or m.created_at >= q.updated_since then true
                           when m.edited_at >= q.updated_since then (select x.edited_at from messages x where x.id = m.id) >= q.updated_since
                           else false end)
                 limit 1) as kept offset 0) entry, q
                 where case when entry.kept is null then false else (exists (select 1 from events state_event
                            where state_event.issue_key = (entry.kept->>'issue_key') and state_event.type in ('issue.created', 'issue.updated', 'issue.closed'))
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = (entry.kept->>'issue_key') and (present_issue.updated_at <= '@CUT@'::timestamptz))) end
                   limit 1) end as kept
            from public.search_texts_nearest('message_block', $11, '@CUT@'::timestamptz, null, $9::vector) e
           where (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'message' and /* visibility predicate: message */item_node.visibility <> 'project'
                      and not /* visibility predicate: message */((item_node.visibility <> 'author' or coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)) and true))
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
  ),
  meaning_message_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_message_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
		cross join lateral (select (present_issue.updated_at <= '@CUT@'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i
  )
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_message_walk w
    left join meaning_message_issues i on i.key = w.kept->>'issue_key'
),
meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, 1 - distance as r
    from meaning_message_candidates where 1 - distance >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
nearest as not materialized (
  select json_build_object(
         'message', (select coalesce(json_agg(n), '[]') from (select * from meaning_message found(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)) n)) as held
)
select held from nearest where $9 is not null''', 'others': r'''
with events as not materialized (select * from public.events where created_at <= '@CUT@'::timestamptz),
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
				where e.issue_key = i.key and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '@CUT@'::timestamptz),
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '@CUT@'::timestamptz),
			(s.payload->>'updated_at')::timestamptz) as updated_at,
		(s.payload->>'closed_at')::timestamptz as closed_at,
		greatest(s.seq, (select max(e.seq) from public.events e
				where e.issue_key = i.key and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= '@CUT@'::timestamptz)) as last_seq,
		public.issue_search_vector(i.key, coalesce(s.payload->>'title', ''), (
			select case when v.markdown is not null then v.markdown else artifact_version_text(v.artifact_id, v.number) end from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= '@CUT@'::timestamptz
			order by v.number desc limit 1)) as search,
		(coalesce(s.payload->>'rank', '') collate "C") as rank,
		(s.payload->>'priority')::smallint as priority,
		s.payload->>'assignee' as assignee,
		(select nullif(x.claim, 'null'::jsonb) from (
			select s.seq, s.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = i.key and e.type in ('issue.claimed', 'issue.released')
					and e.created_at <= '@CUT@'::timestamptz
				order by e.seq desc limit 1)
		) x order by x.seq desc limit 1)->'actor' as claimed_by,
		((select nullif(x.claim, 'null'::jsonb) from (
			select s.seq, s.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = i.key and e.type in ('issue.claimed', 'issue.released')
					and e.created_at <= '@CUT@'::timestamptz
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
						and sx.created_at <= '@CUT@'::timestamptz
					order by sx.seq desc limit 1)
			limit 1) s),
projects as not materialized (select p.key as key,
		p.name as name,
		p.next_number - (
			select count(*) from public.events e
			where e.type = 'issue.created' and e.created_at > '@CUT@'::timestamptz and e.payload->>'project' = p.key
		)::integer as next_number,
		p.created_at as created_at,
		coalesce((select e.seq from public.events e where e.project_key = p.key and e.created_at <= '@CUT@'::timestamptz
			order by e.seq desc limit 1), 0) as last_seq,
		coalesce(
			(select e.payload->>'assignee' from public.events e
				where e.project_key = p.key and e.type in ('settings.project_default_assignee.updated') and e.created_at <= '@CUT@'::timestamptz
				order by e.seq desc limit 1),
			case when '@CUT@'::timestamptz >= '2026-11-15T07:01:28Z'::timestamptz and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('settings.project_default_assignee.updated') and e.created_at > '@CUT@'::timestamptz)
			then p.default_assignee end) as default_assignee,
		coalesce(
			(select array(select jsonb_array_elements_text((case jsonb_typeof(e.payload->'gated_steps') when 'array' then e.payload->'gated_steps' else '[]'::jsonb end))) from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '@CUT@'::timestamptz
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '@CUT@'::timestamptz)
			then p.gated_steps else '{}'::text[] end) as gated_steps,
		p.owner as owner,
		p.visibility as visibility,
		p.slack_channels as slack_channels,
		p.slack_channels_changed_at as slack_channels_changed_at,
		case
			when exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '@CUT@'::timestamptz
					and e.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230))
			then (select e.payload->>'default_repo' from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '@CUT@'::timestamptz
					and e.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230)
				order by e.seq desc limit 1)
			when '@CUT@'::timestamptz >= (select m.applied_at from public.schema_migrations m where m.version = 20261119000230) and not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '@CUT@'::timestamptz)
			then p.default_repo
			else null::text
		end as default_repo,
		coalesce(
			(select coalesce((e.payload->>'proven_sessions')::boolean, false) from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at <= '@CUT@'::timestamptz
				order by e.seq desc limit 1),
			case when not exists (
				select from public.events e
				where e.project_key = p.key and e.type in ('project.created', 'project.updated') and e.created_at > '@CUT@'::timestamptz)
			then p.proven_sessions else false end) as proven_sessions
	from public.projects p
	where p.created_at <= '@CUT@'::timestamptz),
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
				where ev.type = 'ask.handed_back' and ev.created_at <= '@CUT@'::timestamptz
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
		where ev.created_at <= '@CUT@'::timestamptz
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
		c.broadcast_position as broadcast_position
	from public.comments c
	cross join lateral (
		select from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered')
			offset 0) r
		where r.created_at <= '@CUT@'::timestamptz
		limit 1
	) created
	cross join lateral (
		select r.id, r.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.created_at <= '@CUT@'::timestamptz
		order by r.id desc limit 1
	) p
	left join lateral (select r.id, r.created_at from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r
		where r.type in ('comment.edited', 'comment.deleted') and r.created_at > '@CUT@'::timestamptz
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
		where r.type in ('comment.edited', 'comment.deleted') and r.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) and r.created_at <= '@CUT@'::timestamptz) limit 1), '')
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
		where r.created_at <= '@CUT@'::timestamptz
		order by r.id desc limit 1
	) p on true
	left join lateral (select r.id, r.created_at from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = m.id::text and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
			offset 0) r
		where r.type in ('message.edited', 'message.deleted') and r.created_at > '@CUT@'::timestamptz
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
		where r.type in ('message.edited', 'message.deleted') and r.created_at >= (select m.applied_at from public.schema_migrations m where m.version = 20261110224508) and r.created_at <= '@CUT@'::timestamptz) limit 1), '')
			when coalesce((p.payload->>'body_truncated')::boolean, false) then ''
			else coalesce(p.payload->>'body', '')
		end as body) b
	where m.created_at <= '@CUT@'::timestamptz),
artifacts as not materialized (select a.id as id,
		a.issue_key as issue_key,
		a.slug as slug,
		coalesce((
			select r.payload->>'previous_name' from public.events r
			where r.type = 'artifact.renamed' and r.payload->'artifact'->>'id' = a.id::text
				and r.created_at > '@CUT@'::timestamptz
			order by r.id limit 1), a.name) as name,
		a.kind as kind,
		a.is_primary as is_primary,
		a.created_by as created_by,
		a.created_at as created_at,
		a.project_key as project_key,
		a.ref_key as ref_key,
		coalesce((select e.seq from public.events e where e.artifact_id = a.id and e.created_at <= '@CUT@'::timestamptz
			order by e.seq desc limit 1), 0) as last_seq,
		a.session_id as session_id,
		case
			when retirement.artifact_id is null then a.role
			when retirement.retired_at <= '@CUT@'::timestamptz then null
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
	where a.created_at <= '@CUT@'::timestamptz
		or (a.created_at <= '@CUT@'::timestamptz + interval '1 hour'
			and (select v.created_at from public.artifact_versions v where v.artifact_id = a.id and v.number = 1) <= '@CUT@'::timestamptz)),
artifact_versions as not materialized (select * from public.artifact_versions where created_at <= '@CUT@'::timestamptz), q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
         $4::text as term, $12::text[] as own_keys,
         $13::text as status_filter, $14::text as author_filter, $15::timestamptz as updated_since,
         $17::jsonb as viewer, $2::text as projects),
text_versions as not materialized (select v.kind, v.id, v.issue_key, v.project_key, v.event_id, v.event_seq, v.started_at, v.body,
        v.spec_artifact_id, v.spec_version,
        case when v.kind = 'issue'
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
  where v.started_at <= '@CUT@'::timestamptz
    and not exists (select from public.search_text_versions l
                     where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq
                       and l.started_at <= '@CUT@'::timestamptz)),
meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, e.id as item, e.distance,
                 case when e.id not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'issue' and /* visibility predicate: issue */item_node.visibility <> 'project'
                      and not /* visibility predicate: issue */((item_node.visibility <> 'author' or coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)) and true)) then (select jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)
                from (
                  with issue_row as materialized (
                    select i.key, i.title, i.status, i.updated_at, present_issue.title as present_title
                      from public.issues present_issue
		cross join lateral (select (present_issue.updated_at <= '@CUT@'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.project_key, present_issue.title, present_issue.status, present_issue.created_by, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.project_key, x.title, x.status, x.created_by, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i, q
                     where present_issue.key = e.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
                  )
                  select * from issue_row
                ) i
                join lateral (
                  select n.body, n.spec_artifact_id, n.spec_version from public.search_text_versions n
                   where n.kind = 'issue' and n.id = i.key and n.started_at <= '@CUT@'::timestamptz
                   order by n.event_seq desc limit 1
                ) v on v.body = i.present_title
                left join public.artifacts present_spec on present_spec.issue_key = i.key and present_spec.is_primary
               where v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)
                   limit 1) end as kept
            from public.search_texts_nearest('issue', $11, '@CUT@'::timestamptz, null, $9::vector) e
          offset 0
        ) tested
       where tested.kept is not null
       limit $7
    ) w
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, 1 - distance as r
    from meaning_issue_candidates where 1 - distance >= $10
),
meaning_ask_candidates as (
  with meaning_ask_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
                 case when true then (select entry.kept
                  from (select (
                select jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at)
                from (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id,
			(a.block_id) as block_id,
			(a.anchor) as anchor,
			(a.author) as author,
			(a.question) as question,
			(a.options) as options,
			(a.answer) as row_answer,
			(a.created_at) as created_at,
			(a.edited_at) as edited_at
		from public.asks a) k
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'ask' and n.id = k.id::text and n.started_at <= '@CUT@'::timestamptz
                   order by n.event_seq desc limit 1
                ) v
                  on v.body = k.question || ' ' || ask_search_suffix(k.options, k.row_answer), q
               where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) and ($2 = '' or coalesce((select present_issue.project_key from public.issues present_issue where present_issue.key = k.issue_key), (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from (
		select (a.id) as id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) b where b.id = k.id)))) = $2
                   or case when k.issue_key is not null then (select present_block.project_key from public.artifacts present_block where present_block.id = k.block_artifact_id) = $2 end) and /* access test */ (nullif((case when (k.issue_key is not null or (select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)) is null) then /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null) end), false) is not null) else /* project access: OwnedRowClause */ coalesce((case when (null::text) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (null::text)), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]) party
					where party not like 'session:%' and party not like 'reader:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ((select q.viewer from q)::jsonb->>'session')) and ('reader:session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), false)
					and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false) end), false) is not null)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '@CUT@'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = k.issue_key) = q.status_filter)
                 and (case when q.updated_since is null or k.created_at >= q.updated_since then true
                           when k.edited_at >= q.updated_since then (select x.edited_at from (
		select (a.id) as id,
			(a.edited_at) as edited_at
		from asks a) x where x.id = k.id) >= q.updated_since
                           else false end)
                 limit 1) as kept offset 0) entry, q
                 where case when entry.kept is null then false else (case when (entry.kept->>'issue_key') is null or $2 = '' then true
                       when (exists (select 1 from events state_event
                            where state_event.issue_key = (entry.kept->>'issue_key') and state_event.type in ('issue.created', 'issue.updated', 'issue.closed'))
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = (entry.kept->>'issue_key') and (present_issue.updated_at <= '@CUT@'::timestamptz))) then (select present_issue.project_key from public.issues present_issue where present_issue.key = (entry.kept->>'issue_key')) = $2
                       else (select (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from (
		select (a.id) as id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) b where b.id = k.id))) = $2 from (
		select (a.id) as id,
			(a.artifact_id) as artifact_id
		from public.asks a) k where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end))
                  end) end
                   limit 1) end as kept
            from public.search_texts_nearest('ask_part', $11, '@CUT@'::timestamptz, null, $9::vector) e
           where (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'ask' and /* visibility predicate: ask */item_node.visibility <> 'project'
                      and not /* visibility predicate: ask */((item_node.visibility <> 'author' or coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)) and true))
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
  ),
  meaning_ask_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_ask_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
		cross join lateral (select (present_issue.updated_at <= '@CUT@'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i
  )
  select w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_ask_walk w
    left join meaning_ask_issues i on i.key = w.kept->>'issue_key'
),
meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_ask_candidates where 1 - distance >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
meaning_message_candidates as (
  with meaning_message_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
                 case when true then (select entry.kept
                  from (select (
                select jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)
                from public.messages m
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'message' and n.id = m.id::text and n.started_at <= '@CUT@'::timestamptz
                   order by n.event_seq desc limit 1
                ) v on v.body = m.body, q
               where m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) and m.deleted_at is null and m.created_at <= '@CUT@'::timestamptz
                  and ($2 = '' or (select present_issue.project_key from public.issues present_issue where present_issue.key = m.issue_key) = $2) and /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null) end), false) is not null)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '@CUT@'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = m.issue_key) = q.status_filter)
                 and (case when q.updated_since is null or m.created_at >= q.updated_since then true
                           when m.edited_at >= q.updated_since then (select x.edited_at from messages x where x.id = m.id) >= q.updated_since
                           else false end)
                 limit 1) as kept offset 0) entry, q
                 where case when entry.kept is null then false else (exists (select 1 from events state_event
                            where state_event.issue_key = (entry.kept->>'issue_key') and state_event.type in ('issue.created', 'issue.updated', 'issue.closed'))
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = (entry.kept->>'issue_key') and (present_issue.updated_at <= '@CUT@'::timestamptz))) end
                   limit 1) end as kept
            from public.search_texts_nearest('message_block', $11, '@CUT@'::timestamptz, null, $9::vector) e
           where (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'message' and /* visibility predicate: message */item_node.visibility <> 'project'
                      and not /* visibility predicate: message */((item_node.visibility <> 'author' or coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($16::jsonb -> 'author')->>'kind', 'id', case when ($16::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($16::jsonb -> 'author')->>'id') else ($16::jsonb -> 'author')->>'id' end), false)) and true))
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
  ),
  meaning_message_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_message_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
		cross join lateral (select (present_issue.updated_at <= '@CUT@'::timestamptz) as unchanged offset 0) i_unchanged
		cross join lateral (
			select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
			union all
			select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
		) i
  )
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_message_walk w
    left join meaning_message_issues i on i.key = w.kept->>'issue_key'
),
meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, 1 - distance as r
    from meaning_message_candidates where 1 - distance >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
nearest as not materialized (
  select json_build_object(
         'issue', (select coalesce(json_agg(n), '[]') from (select * from meaning_issue found(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)) n),
         'ask', (select coalesce(json_agg(n), '[]') from (select * from meaning_ask found(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers, issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)) n)) as held
)
select held from nearest where $9 is not null'''}
COPY = r'''-- The nearest texts of one kind, compared on the half-precision vectors of meaning_vectors.item_vector, which stand in the
-- row for messages, parts of asks and issues alone. Form C runs copy_first; form D runs copy_ahead, the same function that may
-- not walk an index row by row, so that PostgreSQL reads the pages of each partition ahead of their use.
--
-- The rows come from embeddings, as today: it says which texts there are, when each was embedded and what it covers.
-- A text takes the vector of its copy only where the copy stands in the partition of the text's own project label, has
-- the searched model, and its owner waits for no repair. Every other text is compared by its vector of embeddings. So a
-- missing copy, a copy left in an old project, a second copy and a deleted message's missing copy change no answer.
-- The coalesce makes PostgreSQL work out the distance where it reads the row: without it the join would carry the vector,
-- and a hash of the copies would hold all of them in shared memory.
create schema if not exists z_near;

create or replace function z_near.copy_first(p_kind text, p_model text, p_by timestamptz, p_project text, p_query public.vector, p_first bigint)
  returns table (id text, covers text[], distance double precision)
  language plpgsql stable rows 4000
  set plan_cache_mode = force_custom_plan
  set max_parallel_workers_per_gather = 2
  set parallel_setup_cost = 10
  set parallel_tuple_cost = 0
  set min_parallel_index_scan_size = 0
  set work_mem = '32MB'
as $$
declare
  v_query constant public.halfvec(1536) := p_query::public.halfvec(1536);
  v_queued constant text[] := array(select distinct r.owner_id from public.meaning_vectors_owner_repairs r where r.kind = p_kind);
begin
  return query
    select compared.id, compared.covers, compared.distance
      from (select x.id, x.covers,
                   case when v.distance < 'NaN' then v.distance else (x.embedding <=> p_query) + 0 end as distance
              from public.embeddings x
              left join (select c.project_key, c.id, coalesce(c.item_vector <=> v_query, 'NaN') as distance
                           from public.meaning_vectors c
                          where c.kind = p_kind and c.model = p_model and (p_project is null or c.project_key = p_project)
                            and split_part(c.id, '#', 1) <> all (v_queued)) v
                on v.id = x.id and v.project_key = x.project_key
             where x.kind = p_kind and x.embedding is not null and x.model = p_model and x.embedded_at <= p_by
               and (p_project is null or x.project_key = p_project)
             order by 3, x.id
             limit p_first) compared;
end
$$;

do $ahead$
declare
  v_text constant text := pg_get_functiondef('z_near.copy_first(text, text, timestamptz, text, public.vector, bigint)'::regprocedure);
  v_new constant text := replace(replace(v_text, 'z_near.copy_first', 'z_near.copy_ahead'), ' SET work_mem TO ', ' SET enable_indexscan TO off SET work_mem TO ');
begin
  if v_new !~ 'enable_indexscan' then raise exception 'copy_ahead is copy_first'; end if;
  execute v_new;
end
$ahead$;

-- Form F: every text by its full vector, as today, where that vector stands in the row of a table of its own (z_near.item_full,
-- which form-c.sql makes). It needs no second distance, so no margin and no read behind it.
create or replace function z_near.full_nearest(p_kind text, p_model text, p_by timestamptz, p_project text, p_query public.vector)
  returns table (id text, covers text[], distance double precision)
  language plpgsql stable rows 30000
  set plan_cache_mode = force_custom_plan
  set max_parallel_workers_per_gather = 2
  set parallel_setup_cost = 10
  set parallel_tuple_cost = 0
  set min_parallel_index_scan_size = 0
  set enable_indexscan = off
  set work_mem = '32MB'
as $$
begin
  return query
    select compared.id, compared.covers, compared.distance
      from (select x.id, x.covers, (coalesce(f.embedding, x.embedding) <=> p_query) + 0 as distance
              from public.embeddings x
              left join z_near.item_full f on f.kind = x.kind and f.id = x.id and f.model = x.model
             where x.kind = p_kind and x.embedding is not null and x.model = p_model and x.embedded_at <= p_by
               and (p_project is null or x.project_key = p_project)
             order by 3, x.id
            offset 0) compared
     where compared.distance < 'NaN';
end
$$;

-- What the controls break: copy_first without one guard each. They must change an answer where the fault is planted.
create or replace function z_near.controls() returns void language plpgsql as $$
declare
  v_text constant text := pg_get_functiondef('z_near.copy_first(text, text, timestamptz, text, public.vector, bigint)'::regprocedure);
  v_from text;
  v_to text;
  v_name text;
  v_new text;
begin
  for v_name, v_from, v_to in values
    ('no_fallback', 'case when v.distance < ''NaN'' then v.distance else (x.embedding <=> p_query) + 0 end', 'coalesce(v.distance, ''NaN'')'),
    ('no_label', ' and v.project_key = x.project_key', ''),
    ('no_queue', 'split_part(c.id, ''#'', 1) <> all (v_queued)', 'true'),
    ('no_model', 'c.model = p_model', 'true')
  loop
    v_new := replace(replace(v_text, v_from, v_to), 'z_near.copy_first', 'z_near.copy_' || v_name);
    if v_new = replace(v_text, 'z_near.copy_first', 'z_near.copy_' || v_name) then
      raise exception 'the control % changes nothing', v_name;
    end if;
    execute v_new;
  end loop;
end
$$;
select z_near.controls();
'''
MARGIN = 0.00137  # the most that a distance of the copy can differ from the exact one
FIRST = {'message_block': 6000, 'ask_part': 6000, 'issue': 1500}  # so many texts of each kind come from the copy
TEN = [36, 37, 39, 40, 41, 59, 60, 61, 90, 96]
SHARE = {0: .94, 36: .94, 37: .96, 39: .98, 40: .96, 41: .96, 59: .95, 60: .89, 61: .93, 90: .97, 96: .92}  # the part of the main statement that waits for the nearest texts, five at a time, in the lane of #17925 on #17803's side
SETTINGS = ["set local client_connection_check_interval = '1s'", 'set local hnsw.ef_search = 400', 'set local hnsw.iterative_scan = relaxed_order',
            'set local plan_cache_mode = force_custom_plan', "set local statement_timeout = '120s'"]
# What the program sets on each of its connections (sessionSettings in internal/dispatch/store/store.go). Without jit off PostgreSQL
# compiles the larger statements first, which the program's never do.
PROGRAM = '-c jit=off -c default_transaction_isolation=read\\ committed -c datestyle=ISO -c intervalstyle=postgres -c bytea_output=hex -c extra_float_digits=3 -c standard_conforming_strings=on'
TYPES = ['text', 'text', 'int', 'text', 'text', 'int', 'int', 'int', 'text', 'float8', 'text', 'text[]', 'text', 'text', 'timestamptz', 'jsonb', 'jsonb', 'boolean', 'timestamptz']
ARGS = ['@QUERY@', '', 20, '@QUERY@', 'MaxWords=24, MinWords=12, MaxFragments=1', 0, 100, 60, '@VECTOR@', 0.25, '@MODEL@', [], '', '', None, {'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True}, '@VIEWER@', False, '@CUT@']
# A person at their own sign-in who is a member of no private project, in the shape of access.VisibilityArgument.
VIEWER = """select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false,
  'sees', coalesce(jsonb_agg(key order by key collate "C") filter (where visibility = 'public'), '[]'::jsonb), 'private', coalesce(bool_or(visibility <> 'public'), false), 'lists', '[]'::jsonb) from public.projects;"""
FORMS = ('E', 'C', 'D', 'F')
OF = {'C': 'E', 'D': 'E', 'F': 'E'}
HALF = {'C': 'z_near.copy_first', 'D': 'z_near.copy_ahead'}  # the forms that compare at half precision first


def stop(why):
    print('PROVES NOTHING:', why)
    sys.exit(2)


def literal(value):
    if value is None: return 'null'
    if isinstance(value, bool): return 'true' if value else 'false'
    if isinstance(value, (int, float)): return repr(value)
    if isinstance(value, dict): value = json.dumps(value)
    if isinstance(value, list): return 'array[' + ','.join(map(literal, value)) + ']::text[]'
    return "'" + str(value).replace("'", "''") + "'"


BLOCK = re.compile(r"""\(
      select tested\.window_id, tested\.covers, tested\.item, tested\.distance, tested\.kept
        from \(
          select e\.id as window_id, e\.covers, (?P<item>.*?) as item, e\.distance,
(?P<test>.*?)
            from public\.search_texts_nearest\('(?P<kind>\w+)', (?P<args>.*?), \$9::vector\) e(?P<filter>.*?)
          offset 0
        \) tested
       where tested\.kept is not null
       limit (?P<depth>\S+)
    \) w\b""", re.S)


def copied(sql, function='z_near.copy_first', margin=MARGIN):
    """The program's statement with each read of the nearest texts taken from the copy."""
    def block(m):
        kind, item, test, args, depth, kept = (m[k] for k in ('kind', 'item', 'test', 'args', 'depth', 'filter'))
        first = FIRST[kind]
        return f"""(
      with first as materialized (
        select n.id, n.covers, n.distance, row_number() over () as place
          from {function}('{kind}', {args}, $9::vector, {first}) n
      ),
      reach as materialized (
        select coalesce(least((select f.distance from first f where f.place = {depth}::bigint * 5 / 4 + 100) + 2 * {margin},
                              (select f.distance from first f where f.place = {first})), 'infinity') as half
      )
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, {item} as item, e.distance,
{test}
            from (
              (select exact.id, exact.covers, exact.distance
                 from (select f.id, f.covers,
                              (select (x.embedding <=> $9::vector) + 0 from public.embeddings x where x.kind = '{kind}' and x.id = f.id) as distance
                         from first f
                        where f.distance <= (select reach.half from reach)
                       offset 0) exact
                where exact.distance <= (select reach.half - {margin} from reach)
                order by exact.distance, exact.id)
              union all
              (select n.id, n.covers, n.distance
                 from public.search_texts_nearest('{kind}', {args}, $9::vector) n
                where (select reach.half < 'infinity' from reach)
                  and n.distance > (select reach.half - {margin} from reach))
            ) e{kept}
          offset 0
        ) tested
       where tested.kept is not null
       limit {depth}
    ) w"""
    made, count = BLOCK.subn(block, sql)
    if count != sql.count('public.search_texts_nearest('): stop(f"{count} of {sql.count('public.search_texts_nearest(')} reads of the nearest texts were found in the statement")
    return made


class Session:
    """One connection: a psql that stays open, so a statement pays no new connection."""
    def __init__(self, dsn):
        self.p = subprocess.Popen(['psql', dsn, '-XqAt', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=terse'], env={**os.environ, 'PGOPTIONS': PROGRAM}, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, bufsize=1 << 20)
        self.said = []
        threading.Thread(target=lambda: [self.said.append(l) for l in self.p.stderr], daemon=True).start()
        self.count = 0

    def run(self, text):
        self.count += 1
        end = f'__END_{self.count}__'
        self.p.stdin.write(f'{text}\n\\echo {end}\n')
        self.p.stdin.flush()
        out = []
        for line in self.p.stdout:
            if line.rstrip('\n') == end: return ''.join(out)
            out.append(line)
        time.sleep(0.2)
        stop('a statement failed: ' + re.sub(r"'[^']{24,}'", "'…'", ' '.join(self.said)[-400:]))

    def close(self):
        self.p.stdin.close()
        self.p.wait()


class Statements:
    """The prepared statements of one form on one connection."""
    def __init__(self, form, dsn, function=None, margin=MARGIN):
        self.form, self.session, self.function, self.margin, self.ready = form, Session(dsn), function or HALF.get(form), margin, set()

    def text(self, part, row, before='', quiet=False):
        cut = row['as_of']
        sql = SQL[part].replace('@CUT@', cut)
        if self.form in HALF: sql = copied(sql, self.function, self.margin)
        if self.form == 'F': sql = sql.replace('public.search_texts_nearest(', 'z_near.full_nearest(')
        name, made = f"near_{part}_{row['n']}", ''
        if name not in self.ready: made = f"prepare {name} ({', '.join(TYPES)}) as {sql};\n"; self.ready.add(name)
        values = [row['vector_text'] if a == '@VECTOR@' else row['query'] if a == '@QUERY@' else row['model'] if a == '@MODEL@' else row['viewer'] if a == '@VIEWER@' else cut if a == '@CUT@' else a for a in ARGS]
        call = f"execute {name} ({', '.join(literal(v) + '::' + t for v, t in zip(values, TYPES))});"
        settings = '; '.join(['begin transaction isolation level repeatable read, read only', *SETTINGS])
        return made, settings + ';', before + call, 'rollback;'

    def answer(self, part, row):
        made, opened, call, closed = self.text(part, row)
        return json.loads(self.session.run('\n'.join((made, opened, call, closed))))

    def clock(self, part, row):
        """The wall time from sending the statement to the end of its answer."""
        made, opened, call, closed = self.text(part, row)
        self.session.run(f'{made}\n{opened}\n\\o /dev/null')
        at = time.perf_counter()
        self.session.run(call)
        took = (time.perf_counter() - at) * 1000
        self.session.run(f'\\o\n{closed}')
        return took

    def explain(self, part, row):
        made, opened, call, closed = self.text(part, row, 'explain (analyze, buffers, settings, format json) ')
        at = time.perf_counter()
        plan = json.loads(self.session.run('\n'.join((made, opened, call, closed))))[0]
        return (time.perf_counter() - at) * 1000, trimmed(plan)


KEPT = ('Node Type', 'Parent Relationship', 'Subplan Name', 'Relation Name', 'Alias', 'Index Name', 'Function Name', 'CTE Name', 'Actual Total Time', 'Actual Startup Time', 'Actual Rows', 'Actual Loops', 'Plan Rows',
        'Shared Hit Blocks', 'Shared Read Blocks', 'Temp Read Blocks', 'Temp Written Blocks', 'Workers Planned', 'Workers Launched', 'Hash Batches', 'Peak Memory Usage', 'Sort Method', 'Sort Space Used', 'Rows Removed by Filter', 'Join Type', 'Parallel Aware')


def trimmed(plan):
    """A plan without its conditions, which hold the words and the vector."""
    def node(n):
        return {**{k: n[k] for k in KEPT if k in n}, **({'Plans': [node(c) for c in n['Plans']]} if 'Plans' in n else {})}
    if 'JIT' in plan: stop('PostgreSQL compiled a statement, which the program turns off')
    return {'Planning Time': plan['Planning Time'], 'Execution Time': plan['Execution Time'], 'JIT': plan.get('JIT', 'absent'), 'Settings': plan.get('Settings', {}), 'Plan': node(plan['Plan'])}


def nodes(plan):
    yield plan
    for child in plan.get('Plans', []): yield from nodes(child)


def seen(plan):
    """Time and blocks of a statement: all of it, the comparison of all texts, the exact distances, and whether today's read ran after all."""
    root = plan['Plan']
    took = lambda n: n.get('Actual Total Time', 0) * n.get('Actual Loops', 1)
    first = [n for n in nodes(root) if n['Node Type'] == 'Function Scan' and n.get('Actual Loops') and (n.get('Function Name') == 'search_texts_nearest' or str(n.get('Function Name')).startswith(('copy_', 'full_')))]
    fell = [n for n in first if n['Function Name'] == 'search_texts_nearest']
    exact = [n for n in nodes(root) if n.get('Relation Name') == 'embeddings' and n['Node Type'] == 'Index Scan' and n.get('Actual Loops')]
    return dict(ms=plan['Planning Time'] + plan['Execution Time'], compared=sum(map(took, first)), fell=len(fell), exact_ms=sum(map(took, exact)), exact=sum(n['Actual Loops'] for n in exact),
                hit=root.get('Shared Hit Blocks', 0), read=root.get('Shared Read Blocks', 0), temp=root.get('Temp Written Blocks', 0))


def rows_of(replay, model, viewer, only):
    found = json.load(open(replay))
    found = found.get('queries', found) if isinstance(found, dict) else found
    found = {int(r['n']): r for r in found}
    missing = [n for n in only if n not in found or not found[n].get('vector')]
    if missing: stop(f'the replay file has no search, or no vector, for {missing}')
    made = []
    for n in only:
        r = found[n]
        if r['project'] != 'none' or r['kinds'] != 'all' or r['mode'] != 'meaning': stop(f"search {n} names a project or a kind ({r['project']}, {r['kinds']}, {r['mode']}), and this statement is for none")
        made.append(dict(n=n, as_of=r['as_of'], query=r['query'], model=model, viewer=viewer, vector_text='[' + ','.join(repr(float(v)) for v in r['vector']) + ']'))
    return made


def check(dsns, rows):
    """What the margin and the copy rest on, read once from each database that has a filled copy."""
    for form in ('C',):
        s = Session(dsns[form])
        for line in s.run("""set max_parallel_workers_per_gather = 4; set parallel_setup_cost = 0; set parallel_tuple_cost = 0;
            select 'CHECK', e.kind, 'texts', count(*), 'without the copy of their project', count(*) filter (where v.id is null), 'copies with another vector whose owner waits for no repair', count(*) filter (where v.item_vector <> e.embedding::public.halfvec(1536) and not exists (select from public.meaning_vectors_owner_repairs r where r.kind = e.kind and r.owner_id = split_part(e.id, '#', 1))),
                   'lengths outside 0.1 to 1000', count(*) filter (where not public.vector_norm(e.embedding) between 0.1 and 1000)
              from public.embeddings e left join public.meaning_vectors v on v.kind = e.kind and v.id = e.id and v.project_key = e.project_key and v.model = e.model
             where e.kind in ('ask_part', 'issue', 'message_block') and e.embedding is not null and e.model is not null group by e.kind order by e.kind;
            select 'CHECK owners that wait for a repair', count(*) from public.meaning_vectors_owner_repairs;
            select 'CHECK', v.kind, 'rows', count(*), 'rows a page', round(count(*)::numeric / count(distinct (v.tableoid, (v.ctid::text::point)[0])), 2), 'outside the row: item_vector', count(pg_column_toast_chunk_id(v.item_vector)),
                   'embedding', count(pg_column_toast_chunk_id(v.embedding)), 'prefix', count(pg_column_toast_chunk_id(v.embedding_prefix)), 'id', count(pg_column_toast_chunk_id(v.id)), 'owner', count(pg_column_toast_chunk_id(v.owner_id)), 'model', count(pg_column_toast_chunk_id(v.model)), 'item_vector null', count(*) filter (where v.item_vector is null)
              from public.meaning_vectors v group by v.kind order by v.kind;
            select 'CHECK', f.kind, 'rows of the full copy', count(*), 'rows a page', round(count(*)::numeric / count(distinct (f.ctid::text::point)[0]), 2), 'outside the row', count(pg_column_toast_chunk_id(f.embedding)), 'unlike embeddings', count(*) filter (where f.embedding <> e.embedding) from z_near.item_full f join public.embeddings e on e.kind = f.kind and e.id = f.id group by f.kind order by f.kind;
            select 'CHECK SIZE of meaning_vectors, its rows', pg_size_pretty(sum(pg_relation_size(c.oid))), 'outside them', pg_size_pretty(sum(pg_relation_size(c.reltoastrelid))), '| of the full copy', (select pg_size_pretty(pg_relation_size('z_near.item_full'))) from pg_inherits i join pg_class c on c.oid = i.inhrelid where i.inhparent = 'public.meaning_vectors'::regclass;""").splitlines(): print(f'form {form}:', line.replace('|', ' '))
        worst = 0.0
        for row in rows:
            v = literal(row['vector_text'])
            worst = max(worst, float(s.run(f"""select coalesce(max(abs((e.embedding <=> {v}::public.vector) - (v.item_vector <=> {v}::public.vector::public.halfvec(1536)))), 0)
              from public.embeddings e join public.meaning_vectors v on v.kind = e.kind and v.id = e.id and v.project_key = e.project_key and v.model = e.model where e.kind in ('ask_part', 'issue', 'message_block') and not exists (select from public.meaning_vectors_owner_repairs r where r.kind = e.kind and r.owner_id = split_part(e.id, '#', 1));""").split()[-1]))
        print(f'form {form}: CHECK the largest difference between a distance of the copy and the exact one: {worst:.7f}; the margin is {MARGIN}{"" if worst <= MARGIN else ": TOO SMALL"}')
        if worst > MARGIN: stop('the margin is too small')
        s.close()


def answers(dsns, rows, out, functions=None):
    """Each form's answer of each search, byte for byte: the texts, their order, their distances and all else the program reads."""
    sides = {f: Statements(f, dsns[f], *((functions or {}).get(f) or ())) for f in dsns}
    unlike = 0
    for row in rows:
        for part, kinds in PARTS.items():
            got = {f: side.answer(part, row) for f, side in sides.items()}
            for kind in kinds:
                want = got['E'][kind]
                for f in got:
                    if f == 'E': continue
                    same = got[f][kind] == want
                    unlike += not same
                    out.write(json.dumps(dict(what='answer', n=row['n'], kind=kind, form=f, same=same, texts=len(want), got=len(got[f][kind]))) + '\n')
                    if not same:
                        at = next((i for i, (x, y) in enumerate(zip(got[f][kind], want)) if x != y), min(len(want), len(got[f][kind])))
                        print(f"ANSWER search {row['n']} {kind} form {f} DIFFERS: {len(got[f][kind])} texts for {len(want)}, first at place {at + 1}")
                if not want: print(f"ANSWER search {row['n']} {kind}: today's form finds no text, so this case proves nothing")
    for side in sides.values(): side.session.close()
    return unlike


median = lambda values: S.median(values) if values else float('nan')
high = lambda values, p: sorted(values)[min(len(values) - 1, int(p * len(values)))] if values else float('nan')


class Worker:
    """What answers one search: for each form two connections, one for each part, as the program has them."""
    def __init__(self, dsns): self.sides = {f: {part: Statements(f, dsns[f]) for part in PARTS} for f in dsns}

    def search(self, form, row, explained):
        got, at = {}, time.perf_counter()
        def one(part):
            side = self.sides[form][part]
            got[part] = side.explain(part, row) if explained else (side.clock(part, row), None)
        threads = [threading.Thread(target=one, args=(part,)) for part in PARTS]
        for t in threads: t.start()
        for t in threads: t.join()
        if len(got) != len(PARTS): os._exit(2)
        return got

    def counted(self, form):
        for s in self.sides[form].values(): s.session.run('select pg_stat_force_next_flush();')

    def close(self):
        for side in self.sides.values():
            for s in side.values(): s.session.close()


READS = """select pg_stat_force_next_flush(); select d.blks_read::bigint || ' ' || d.blks_hit::bigint || ' ' || (select coalesce(sum(reads), 0)::bigint || ' ' || coalesce(sum(read_bytes), 0)::bigint || ' ' || round(coalesce(sum(read_time), 0))::bigint
  from pg_stat_io where backend_type in ('client backend', 'background worker', 'io worker') and object = 'relation') from pg_stat_database d where d.datname = current_database();"""


def lane(name, dsns, rows, out, together, passes, explained):
    """Each form asks all searches, `together` at a time, pass after pass. The first pass of each form counts for nothing."""
    workers, forms, held = [Worker(dsns) for _ in range(together)], list(dsns), collections.defaultdict(list)
    books, outside = {f: Session(dsns[f]) for f in dsns}, collections.defaultdict(list)
    read = lambda form: [int(x) for x in books[form].run(READS).split()[-5:]]
    for turn in range(passes + 1):
        order = rows[:]
        random.Random(7377 + turn).shuffle(order)
        for form in forms[turn % len(forms):] + forms[:turn % len(forms)]:
            left, lock, before = order[:], threading.Lock(), read(form)
            def work(worker):
                while True:
                    with lock:
                        if not left: return
                        row = left.pop(0)
                    got = worker.search(form, row, explained)
                    with lock:
                        out.write(json.dumps(dict(what=name, turn=turn, form=form, n=row['n'], explained=explained, ms={p: round(g[0], 1) for p, g in got.items()}, **({'plans': {p: g[1] for p, g in got.items()}} if explained else {}))) + '\n')
                        if turn: held[form, row['n']].append(got)
            threads = [threading.Thread(target=work, args=(w,)) for w in workers]
            for t in threads: t.start()
            for t in threads: t.join()
            for w in workers: w.counted(form)
            after = read(form)
            outside[form].append([(after[i] - before[i]) / len(rows) for i in range(5)])
    for s in [*workers, *books.values()]: s.close()
    print(f'\nBLOCKS {name}: for each search, from outside the shared buffers and from inside, in the pass that counts for nothing and in the median of the others; and the requests to the system for the pages from outside')
    for f in forms: print(f'  {f:2}  first {outside[f][0][0]:8.0f} {outside[f][0][1]:9.0f}   later {median([o[0] for o in outside[f][1:]]):8.0f} {median([o[1] for o in outside[f][1:]]):9.0f}   requests {median([o[2] for o in outside[f][1:]]):7.0f}')
    return held


VECTORS = """with t as (select c.oid, c.reltoastrelid from pg_class c where c.oid in ('public.embeddings'::regclass, 'z_near.item_full'::regclass) or c.oid in (select inhrelid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass)),
  r as (select oid from t union select reltoastrelid from t where reltoastrelid <> 0), every as (select oid from r union select indexrelid from pg_index where indrelid in (select oid from r))
  select string_agg(oid::text, ',') from every;"""


def cold(dsns, rows, out, turns):
    """Each search of each form finds no page of the vector tables in the shared buffers. One search at a time."""
    worker, book, found = Worker(dsns), Session(dsns['E']), collections.defaultdict(list)
    book.run('create extension if not exists pg_buffercache;')
    oids = book.run(VECTORS).strip()
    direct = book.run('show debug_io_direct;').strip()
    print(f"\nCOLD: debug_io_direct is '{direct}'" + ('' if 'data' in direct else ': THE PAGES COME FROM THE MEMORY OF THE SYSTEM, so the times say nothing about a disk; the counts hold'))
    for side in worker.sides.values():
        for s in side.values(): s.session.run('set track_io_timing = on;')
    for turn in range(turns):
        for at, row in enumerate(rows):
            forms = list(FORMS[(turn + at) % len(FORMS):] + FORMS[:(turn + at) % len(FORMS)])
            for form in forms:
                book.run(f"select count(*) from (select pg_buffercache_evict_relation(o::regclass) from unnest(array[{oids}]::oid[]) o offset 0) x;")
                before = [int(x) for x in book.run(READS).split()[-5:]]
                got = worker.search(form, row, turn % 2 == 1)
                worker.counted(form)
                after = [int(x) for x in book.run(READS).split()[-5:]]
                io = [y - x for x, y in zip(before, after)]
                found[form, turn % 2].append((max(g[0] for g in got.values()), *io, *[sum(seen(g[1])[k] if g[1] else 0 for g in got.values()) for k in ('exact', 'exact_ms', 'compared')]))
                out.write(json.dumps(dict(what='cold', turn=turn, form=form, n=row['n'], explained=turn % 2 == 1, io=io, ms={p: round(g[0], 1) for p, g in got.items()}, **({'plans': {p: g[1] for p, g in got.items()}} if turn % 2 else {}))) + '\n')
    print('form  explain   wait ms  (lowest, highest)   pages read  requests   MB read   ms of reading, all processes   pages from memory | with EXPLAIN: exact texts, ms of their distances, ms of the comparison of all texts')
    for (form, explained), got in sorted(found.items(), key=lambda x: (x[0][1], FORMS.index(x[0][0]))):
        m = [median([g[i] for g in got]) for i in range(9)]
        print(f"{form:4}  {'yes' if explained else 'no ':3} {m[0]:12.0f}  ({min(g[0] for g in got):.0f}, {max(g[0] for g in got):.0f}) {m[1]:12.0f} {m[3]:9.0f} {m[4] / 1e6:9.0f} {m[5]:10.0f} {m[2]:20.0f}" + (f'          | {m[6]:.0f}, {m[7]:.0f}, {m[8]:.0f}' if explained else ''))
    for f, e in OF.items():
        each = sorted(x[0] - y[0] for x, y in zip(found[e, 0], found[f, 0]))
        print(f"SAVED cold: form {f} against {e}, the median over the {len(rows)} searches: {median(each):.0f} ms (each, sorted: {' '.join(f'{x:.0f}' for x in each)})")
    for s in (worker, book): s.close()


def told(name, held, rows, explained):
    wait = lambda got: max(g[0] for g in got.values())
    print(f"\n== {name}: the wait for both parts of a search, in ms: median of its reads, and what the whole main statement would save")
    print('search ' + ' '.join(f'{f:>7}' for f in FORMS) + ''.join(f'{f + " saves":>10}' for f in OF) + '  | of the main statement, in the same order')
    for row in rows:
        m = {f: median([wait(g) for g in held[f, row['n']]]) for f in FORMS}
        share = SHARE[row['n']] if name.startswith('five') else SHARE[0]
        print(f"{row['n']:6} " + ' '.join(f'{m[f]:7.0f}' for f in FORMS) + ''.join(f'  {100 * (1 - m[f] / m[e]):6.0f} %' for f, e in OF.items()) + '  |                       ' + ''.join(f'{100 * share * (1 - m[f] / m[e]):4.0f} %' for f, e in OF.items()))
    saved = {f: [median([wait(g) for g in held[e, row['n']]]) - median([wait(g) for g in held[f, row['n']]]) for row in rows] for f, e in OF.items()}
    for f, e in OF.items(): print(f"SAVED {name}: form {f} against {e}, the median over the {len(rows)} searches of what each saves at its own median: {median(saved[f]):.0f} ms (each, sorted: {' '.join(f'{x:.0f}' for x in sorted(saved[f]))})")
    for p, label in ((0.5, 'median'), (0.95, 'p95'), (0.99, 'p99')):
        v = {f: high([wait(g) for row in rows for g in held[f, row['n']]], p) for f in FORMS}
        print(f'{label:>6} ' + ' '.join(f'{v[f]:7.0f}' for f in FORMS) + ''.join(f'  {100 * (1 - v[f] / v[e]):6.0f} %' for f, e in OF.items()))
    if not explained: return
    print(f'-- {name}: where the time and the blocks go, medians over all searches; "compared" is the function that compares every text')
    print('part      form   whole  compared  exact ms  exact texts      hit     read   temp  fell back')
    for part in PARTS:
        for f in FORMS:
            s = [seen(g[part][1]) for row in rows for g in held[f, row['n']]]
            m = {k: median([x[k] for x in s]) for k in s[0]}
            print(f"{part:9} {f:2}  {m['ms']:7.0f} {m['compared']:9.0f} {m['exact_ms']:9.1f} {m['exact']:12.0f} {m['hit']:8.0f} {m['read']:8.0f} {m['temp']:6.0f}  {sum(bool(x['fell']) for x in s) if f in OF else '-'} of {len(s)}")
    for f in OF:
        for part in PARTS:
            fell = {row['n']: sum(bool(seen(g[part][1])['fell']) for g in held[f, row['n']]) for row in rows}
            print(f"form {f}, {part}: today's read ran as well in " + (', '.join(f'search {n} ({c} of {len(held[f, n])} reads)' for n, c in fell.items() if c) or 'no search'))
            print(f"form {f}, {part}: texts compared exactly, by search: " + ', '.join(f"{row['n']}: {median([seen(g[part][1])['exact'] for g in held[f, row['n']]]):.0f}" for row in rows))


def inner(dsns, rows, out):
    """The plan inside the function of each form, for one search of the ten: its scans, joins, workers and sorts."""
    row = rows[len(rows) // 2]
    for form in FORMS:
        s = Session(dsns[form])
        s.run("load 'auto_explain'; set auto_explain.log_min_duration = 0; set auto_explain.log_nested_statements = on; set auto_explain.log_analyze = on; set auto_explain.log_buffers = on; set auto_explain.log_timing = on; set auto_explain.log_parameter_max_length = 0; set auto_explain.log_format = json; set client_min_messages = log;")
        for kind in ('message_block', 'ask_part', 'issue'):
            first = FIRST[kind]
            call = f"public.search_texts_nearest('{kind}', {literal(row['model'])}, '{row['as_of']}', null, {literal(row['vector_text'])}::vector)" if form == 'E' else f"z_near.full_nearest('{kind}', {literal(row['model'])}, '{row['as_of']}', null, {literal(row['vector_text'])}::vector)" if form == 'F' else f"{HALF[form]}('{kind}', {literal(row['model'])}, '{row['as_of']}', null, {literal(row['vector_text'])}::vector, {first})"
            for turn in range(2):
                s.said.clear()
                s.run(f'select count(*) from {call};')
                time.sleep(0.3)
            text = ''.join(s.said)
            plans = [p for p in (loads(text, m.start()) for m in re.finditer(r'^\{', text, re.M)) if p]
            plans = [p for p in plans if any(n.get('Relation Name') == 'embeddings' for n in nodes(p['Plan']))]
            if not plans: print(f'INNER {form} {kind}: no plan was logged'); continue
            plan = plans[0]['Plan']
            out.write(json.dumps(dict(what='inner', form=form, kind=kind, n=row['n'], plan=trimmed({'Planning Time': 0, 'Execution Time': 0, 'Plan': plan})['Plan'])) + '\n')
            print(f'INNER {form} {kind}: {plan["Actual Total Time"]:.0f} ms')
            parts = collections.defaultdict(lambda: [0, 0, 0, 0])
            def walk(n, depth):
                held = re.sub(r'meaning_vectors_\w+', 'meaning_vectors', n.get('Relation Name', ''))
                if held == 'meaning_vectors' or n['Node Type'] == 'Bitmap Index Scan':
                    p = parts[depth, n['Node Type'], held]; p[0] += 1; p[1] += n['Actual Total Time'] * n['Actual Loops']; p[2] += n['Actual Rows'] * n['Actual Loops']; p[3] += n.get('Shared Hit Blocks', 0) + n.get('Shared Read Blocks', 0)
                else:
                    print(f"      {'  ' * depth}{n['Node Type']} {n.get('Join Type', '')} {held}: {n['Actual Total Time']:.0f} ms, {n['Actual Rows']:.0f} rows, {n['Actual Loops']} loops, {n.get('Shared Hit Blocks', 0)} hit, {n.get('Shared Read Blocks', 0)} read"
                          + ''.join(f', {k} {n[k]}' for k in ('Workers Launched', 'Hash Batches', 'Sort Method') if k in n))
                for c in n.get('Plans', []): walk(c, depth + 1)
            walk(plan, 0)
            for (depth, node, held), (count, ms, got, blocks) in parts.items(): print(f'      in {count} nodes {node} {held}: {ms:.0f} ms over all workers, {got:.0f} rows, {blocks} blocks')
        s.close()


def loads(text, at):
    try: return json.JSONDecoder().raw_decode(text, at)[0]
    except ValueError: return None


def main():
    if len(sys.argv) < 3: stop(__doc__.split('\n')[0])
    options = dict(a.split('=', 1) for a in sys.argv[3:])
    base = U.urlsplit(os.environ.get('DISPATCH_TEST_DATABASE_URL') or stop('DISPATCH_TEST_DATABASE_URL is not set'))
    at = lambda name: U.urlunsplit(base._replace(path='/' + name))
    dsns = dict.fromkeys(FORMS, at(options.get('db', 'z_fill_b')))
    only, skip = [int(n) for n in options['only'].split(',')] if 'only' in options else TEN, options.get('skip', '').split(',')
    os.makedirs(sys.argv[2], exist_ok=True)
    if 'bar' in options: ARGS[9] = float(options['bar']); print('THE BAR OF NEARNESS IS', ARGS[9], 'and not the program\'s: this is a try')
    s = Session(dsns['E']); s.run('set client_min_messages = warning;\n' + COPY); s.close()
    s = Session(dsns['E'])
    model = s.run("select model from public.embeddings where kind = 'issue' and embedding is not null limit 1;").strip()
    viewer = s.run(VIEWER).strip()
    print('READER a person who sees', len(json.loads(viewer)['sees']), 'projects; private projects exist:', json.loads(viewer)['private'])
    print('SERVER, AS THE PROGRAM CONNECTS', s.run("select string_agg(name || ' ' || current_setting(name), ', ' order by name) from pg_settings where name in ('shared_buffers', 'max_parallel_workers', 'max_worker_processes', 'max_parallel_workers_per_gather', 'effective_io_concurrency', 'io_method', 'io_combine_limit', 'debug_io_direct', 'jit', 'default_transaction_isolation', 'extra_float_digits', 'work_mem', 'server_version');").strip(), '| processors', os.cpu_count())
    s.close()
    rows = rows_of(sys.argv[1], model, viewer, only)
    for form in ('E', 'D'):
        for part in PARTS:
            side = Statements(form, dsns[form])
            for turn, state in enumerate(('off', 'on', 'off')):
                made, opened, call, closed = side.text(part, rows[0], 'explain (analyze, format json) ')
                plan = json.loads(side.session.run(f"{made}\n{opened}\nset local jit = {state};\n{call}\n{closed}"))[0]
                if turn: print(f"JIT {state}, form {form}, {part}: {plan['Planning Time'] + plan['Execution Time']:.0f} ms; the plan's part JIT:", json.dumps({k: v for k, v in plan['JIT'].items() if k in ('Functions', 'Timing')}) if 'JIT' in plan else 'absent')
            side.session.close()
    with open(os.path.join(sys.argv[2], 'near.jsonl'), 'w') as out:
        if 'check' not in skip: check(dsns, rows)
        unlike = answers(dsns, rows, out)
        cases = len(rows) * 3 * len(OF)
        print(f"ANSWERS {cases - unlike} of {cases} are the same, byte for byte, as today's: {len(rows)} searches, three kinds of texts, the forms {', '.join(OF)}")
        if 'inner' not in skip: inner(dsns, rows, out)
        if 'cold' not in skip: cold(dsns, rows, out, int(options.get('cold', 2)))
        if 'alone' not in skip: told('one at a time, with EXPLAIN', lane('alone', dsns, rows, out, 1, int(options.get('rounds', 5)), True), rows, True)
        if 'alone' not in skip: told('one at a time, by the clock, without EXPLAIN', lane('alone-clock', dsns, rows, out, 1, int(options.get('passes', 6)), False), rows, False)
        if 'five' not in skip:
            told('five at a time, with EXPLAIN', lane('five-explained', dsns, rows, out, 5, int(options.get('rounds', 5)), True), rows, True)
            told('five at a time, by the clock, without EXPLAIN', lane('five-clock', dsns, rows, out, 5, int(options.get('passes', 6)), False), rows, False)
    print('\nEVERY ANSWER IS THE SAME in the four forms' if not unlike else f'\n{unlike} ANSWERS DIFFER: the form goes no further')
    sys.exit(1 if unlike else 0)


if __name__ == '__main__': main()
