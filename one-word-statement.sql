
with q as not materialized (select websearch_to_tsquery('english', regexp_replace(regexp_replace(regexp_replace($1, '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v(!&|<])(--[-]*[!&|()<]*[^- \t\n\r\f\v"!&|()<](?:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<])?)([()!&|<]*)(?=[ \t\n\r\f\v"]|$)', '\1"\2"\3', 'g'), '(?<=^[^"]*(?:"[^"]*"[^"]*)*)(^|[ \t\n\r\f\v])([-(!&|<]*)([^ \t\n\r\f\v"]*:[^ \t\n\r\f\v"]*[^ \t\n\r\f\v"!&|()<:])([)!&|<:]*)(?=[ \t\n\r\f\v"]|$)', '\1\2"\3"\4', 'g'), '(^|[ \t\n\r\f\v!&|()<"])(?<=^[^"]*(?:"[^"]*"[^"]*)*)((?:or|oR|Or)(?:[^-_[:alnum:] \t\n\r\f\v!&|()<"][^ \t\n\r\f\v!&|()<"]*)?)(?=[ \t\n\r\f\v!&|()<"]|$)', '\1"\2"', 'g')) as tsq,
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
  where v.started_at <= '2026-12-31T12:00:00.000000Z'::timestamptz
    and v.ended_at > '2026-12-31T12:00:00.000000Z'::timestamptz),
status_comment_versions as materialized (
  select 'comment'::text as kind, c.id::text as id, c.issue_key, v.project_key,
         public.search_vector('', public.search_text((select coalesce(string_agg(case
    when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then case when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(b.key, '-', 1))), false)
      then 'Dispatch changed this issue because of an issue.' else line.text end
    when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(b.key, '-', 1))), false) then case
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'moved from `') then '- an issue moved (`include_children`)'
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'removed from ') then '- an issue was removed (`unlink_children`)'
      else '- an issue' end
    when starts_with(line.text, 'Dispatch ') then
      (with intro0 as materialized (select line.text),
    intro1 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro0 i
      cross join lateral (select strpos(i.text, '''s status change of ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 20 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro2 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro1 i
      cross join lateral (select strpos(i.text, ' with ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 6 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro3 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro2 i
      cross join lateral (select strpos(i.text, 'Dispatch removed this issue from ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 33 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro4 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro3 i
      cross join lateral (select strpos(i.text, 'reopened ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 9 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro5 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro4 i
      cross join lateral (select strpos(i.text, 'because ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 8 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ) select text from intro5)
    else line.text end, chr(10) order by line.n), v.body)
    from string_to_table(v.body, chr(10)) with ordinality line(text, n)
    cross join lateral (select case
      when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then substring(substr(line.text, 38) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)')
      when starts_with(line.text, '- ') then substring(substr(line.text, 3) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?: |$)') end as key) b))) as search
    from public.comments c
   cross join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'comment' and n.id = c.id::text and n.started_at <= '2026-12-31T12:00:00.000000Z'::timestamptz
                   order by n.event_seq desc limit 1
                ) v
   where (not (coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false)))
     and c.deleted_at is null and ((c.author->>'kind' = 'system' and c.author->>'id' = 'parent-status-rule') is true)
),
text_matched as materialized (
  select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.issue_key, v.project_key, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) <> 'T' and v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery and true
             and ($2 = '' or v.issue_key is null or v.project_key = $2) and (v.kind <> 'comment' or v.id not in (select id from status_comment_versions))
          offset 0) v, q
   where v.search @@ q.tsq
  union all
  select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.issue_key, v.project_key, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) = 'T' and true
             and ($2 = '' or v.issue_key is null or v.project_key = $2) and (v.kind <> 'comment' or v.id not in (select id from status_comment_versions))
          offset 0) v, q
   where v.search @@ q.tsq
  union all
  select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r
    from status_comment_versions v, q where v.search @@ q.tsq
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
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]) party
					where party not like 'session:%' and party not like 'reader:%'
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
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (owned_file.session_id) is not null then array['session:' || (owned_file.session_id)] end)::text[]) party
					where party not like 'session:%' and party not like 'reader:%'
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
),
text_visible as materialized (
  select w.kind, w.id, w.issue_key, w.created_at, w.r, b.r as bound
    from text_standing w join text_bounds b on b.kind = w.kind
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
		from graph_nodes visible_node where visible_node.kind = (case case w.kind when 'document' then 'artifact' else w.kind end when 'lens_block' then 'block' else case w.kind when 'document' then 'artifact' else w.kind end end) and visible_node.id = case case w.kind when 'document' then 'artifact' else w.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = w.id) else w.id end), true))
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
		cross join lateral (select (present_issue.updated_at <= '2026-12-31T12:00:00.000000Z'::timestamptz) as unchanged offset 0) i_unchanged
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
       '[]',
       (select coalesce(json_agg(o), '[]') from (
          select rest.kind, string_agg(rest.id, ' ') as ids
            from (select v.kind, v.id from text_visible v where v.r < v.bound
                  union all
                  select t.kind, t.id from text_tied t where t.place > $3) rest
           group by rest.kind) o)
