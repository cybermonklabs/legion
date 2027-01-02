select matched.kind, matched.id from (select s.kind, s.id from search_items s where (($2 = '' or s.project_key = $2)) is true and (numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
          or numnode(plainto_tsquery('english', $1)) = 0 and $3 <> '' and s.search @@ $3::tsquery)
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and ($3 = '' or s.search @@ $3::tsquery)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($9::text[], $10::text[]) dropped(kind, id)) and not (s.kind = 'comment' and ((not (coalesce(($8::jsonb->>'all')::boolean, false) or coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))) and ((s.author->>'kind' = 'system' and s.author->>'id' = 'parent-status-rule') is true)))
  union all
  select 'comment'::text, candidate.id from (select s.id, s.written_at, c.body
          from (select c.id, c.body from public.comments c
                 where true and (not (coalesce(($8::jsonb->>'all')::boolean, false) or coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false)))
                   and ($5 = '' or $5 = 'parent-status-rule')
                   and c.deleted_at is null and ((c.author->>'kind' = 'system' and c.author->>'id' = 'parent-status-rule') is true)
                 offset 0) c
         cross join lateral (
           select status_item.* from search_items status_item
            where status_item.kind = 'comment' and status_item.id = c.id::text
           offset 0) s
         where ($2 = '' or s.project_key = $2)
     and (case s.kind
	  when 'issue' then exists (select from issues i where i.key = s.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (i.project_key)), false), false) is not null) offset 0)
	  when 'document' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) a_key join artifacts a on a.id = a_key.id
	    join projects p on p.key = a.project_key
	    where (a.kind = 'doc' and exists (select from document_search d where d.artifact_id = a.id)
	           or a.kind = 'file' and exists (select from file_text f where f.artifact_id = a.id and f.state = 'text'))
	      and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
	      and ($2 = '' or a.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (a.project_key)), false), false) is not null) offset 0)
	  when 'comment' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) c_key join comments c on c.id = c_key.id
	    left join issues i on i.key = c.issue_key
	    left join artifacts a on a.id = c.artifact_id
	    where c.deleted_at is null and (c.issue_key is not null or c.artifact_id is not null) and ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  when 'ask' then exists (select from (select (case when pg_input_is_valid(s.id, 'uuid') then (s.id)::uuid end) as id offset 0) k_key join (
		select (a.id) as id,
			(a.issue_key) as issue_key,
			(a.artifact_id) as artifact_id,
			(a.block_artifact_id) as block_artifact_id
		from asks a) k on k.id = k_key.id
	    left join issues i on i.key = k.issue_key
	    left join lateral (select coalesce(k.artifact_id, k.block_artifact_id) as id offset 0) a_key on true
	    left join artifacts a on a.id = a_key.id
	    where ($2 = '' or coalesce(i.project_key, a.project_key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, a.project_key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (coalesce(i.project_key, a.project_key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false)
		or ((('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(($8::jsonb->>'open')::boolean, false) and (not coalesce(($8::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(($8::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($8::jsonb->>'session')) and ('reader:session:' || ($8::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $8::jsonb)), false) and (coalesce(($8::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $8::jsonb,
			case when coalesce(($8::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($8::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($8::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), false) or exists (
						select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $8::jsonb->>'session'
		or (coalesce(($8::jsonb->>'open')::boolean, false) and not coalesce(($8::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $8::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($8::jsonb->>'open')::boolean, false) and (select coalesce((
			public.session_clause_visible(reader.asked, reader.viewer, reader.filled)
			or exists (select from public.agent_sessions used where used.id = reader.asked and used.target_project_keys && reader.sees offset 0)
				and (not reader.private or reader.filled and not exists (
					select from (
						select placed.project_key from public.session_projects placed where placed.session_id = reader.asked
						union all
						select reached.project_key from public.session_reached_projects reached where reached.session_id = reader.asked
						union all
						select unnest(used.target_project_keys || used.project_key) from public.agent_sessions used where used.id = reader.asked
					) held
					join public.projects hidden on hidden.key = held.project_key and hidden.visibility = 'private'
					where not (held.project_key = any(reader.sees))
					offset 0))
			) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = reader.person
				where not (seen.key = any(reader.sees)) and (seen.owner = reader.person
					or exists (select 1 from public.project_access listed
						where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = reader.person offset 0)
					or exists (select 1 from public.project_access listed
						join public.access_group_members member on member.group_name = listed.principal
						where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = reader.person offset 0)
					or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0
			), false)
			from (select given.asked, given.viewer, coalesce((given.viewer->>'private')::boolean, false) as private, given.viewer->>'person' as person,
				array(select jsonb_array_elements_text(given.viewer->'sees')) as sees, exists (select from public.session_projects_filled offset 0) as filled
				from (select (substr(party, 9))::text as asked, $8::jsonb as viewer) given offset 0) reader)), false))
				offset 0))), false) end), false), false) is not null) offset 0)
	  else false end)
     and ($4 = '' or exists (select from issues i where i.key = s.issue_key and i.status = $4))
     and ($5 = '' or s.author->>'id' = $5)
     and ($6::timestamptz is null or case when s.kind = 'issue' then (select i.updated_at from issues i where i.key = s.id) else s.written_at end >= $6)
     and (true or $7::jsonb is null)
     and (s.kind, s.id) not in (select dropped.kind, dropped.id from unnest($9::text[], $10::text[]) dropped(kind, id))
        offset 0) candidate
   cross join lateral (select public.search_text((select coalesce(string_agg(case
    when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then case when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(b.key, '-', 1))), false)
      then 'Dispatch changed this issue because of an issue.' else line.text end
    when b.key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(b.key, '-', 1))), false) then case
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'moved from `') then '- an issue moved (`include_children`)'
      when starts_with(substr(line.text, 4 + char_length(b.key)), 'removed from ') then '- an issue was removed (`unlink_children`)'
      else '- an issue' end
    when starts_with(line.text, 'Dispatch ') then
      (with intro0 as materialized (select line.text),
    intro1 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro0 i
      cross join lateral (select strpos(i.text, '''s status change of ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 20 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro2 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro1 i
      cross join lateral (select strpos(i.text, ' with ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 6 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro3 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro2 i
      cross join lateral (select strpos(i.text, 'Dispatch removed this issue from ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 33 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro4 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro3 i
      cross join lateral (select strpos(i.text, 'reopened ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 9 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ),
    intro5 as materialized (
      select case when m.name is not null and not /* project access: ProjectClause */ coalesce((coalesce(($8::jsonb->>'all')::boolean, false) or ($8::jsonb->'sees') ? (split_part(m.name, '-', 1))), false)
        then overlay(i.text placing 'an issue' from key.at for char_length(m.name))
        else i.text end as text
      from intro4 i
      cross join lateral (select strpos(i.text, 'because ') as at) p
      cross join lateral (select case when p.at > 0 then p.at + 8 end as at) key
      cross join lateral (select substring(substr(i.text, key.at) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)') as name) m
    ) select text from intro5)
    else line.text end, chr(10) order by line.n), candidate.body)
    from string_to_table(candidate.body, chr(10)) with ordinality line(text, n)
    cross join lateral (select case
      when starts_with(line.text, 'Dispatch''s parent status rule (R24): ') then substring(substr(line.text, 38) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?:[ ,.]|$)')
      when starts_with(line.text, '- ') then substring(substr(line.text, 3) collate "C" from '^([A-Z][A-Z0-9]{1,9}-[0-9]+)(?: |$)') end as key) b)) as text offset 0) normalized
   cross join lateral (select public.search_vector('', normalized.text) as search offset 0) projected
   where (numnode(plainto_tsquery('english', $1)) > 0 and projected.search @@ replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery
          or numnode(plainto_tsquery('english', $1)) = 0 and $3 <> '' and projected.search @@ $3::tsquery) and ($3 = '' or projected.search @@ $3::tsquery)
   limit $11::bigint) matched(kind, id)