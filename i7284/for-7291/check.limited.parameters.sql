select /* refs.Edges */ kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind from (select case when held.kind = 'needs' and held.other_kind = 'issue' and held.at_block is null then 'blocked_by' when held.kind = 'part_of' and held.other_kind = 'issue' and held.at_block is null then 'child_of' when held.kind = 'part_of' and held.other_kind = 'artifact' and held.at_block is null then 'attached_to' else held.kind end, held.other_kind, held.other_id, held.created_at, held.source_seq, held.at_block, held.dependency_kind
		from (select g.kind, g.from_kind, (case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end), g.created_at, g.source_seq, null::text, g.dependency_kind
			from graph_ties g where g.to_kind = 'issue' and g.to_id = (select $1::text) and g.from_kind not in ('message', 'message_block') and /* visibility predicate: every kind */(((case when g.from_kind = 'block' and ((case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end) like 'lens/%') then 'lens_block' else g.from_kind end) not in ('constraint', 'interaction', 'lens', 'lens_block', 'refs_author_compared_test', 'refs_credential_compared_test', 'risk') or coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then (case when visible_node.kind = 'interaction' and visible_node.attributes->>'source' = 'going_runs' then coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false) and coalesce($2::jsonb @> '{"person_scope":true}'::jsonb, false) else coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($2::jsonb - 'author'::text - 'person_scope'::text), false) end) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case g.from_kind when 'lens_block' then 'block' else g.from_kind end) and visible_node.id = case g.from_kind when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = (case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end)) else (case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end) end), true)) and not (case when (case when g.from_kind = 'block' and ((case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end) like 'lens/%') then 'lens_block' else g.from_kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		then exists (with recursive stale_walk (kind, id, below) as (
			select (g.from_kind)::text, ((case when g.from_kind = 'artifact' and g.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = g.from_id), g.from_id)
		else g.from_id end))::text, null::text
			union
			select placed.to_kind, placed.to_id, case when stale_walk.kind = 'lens' then stale_walk.id end
			from stale_walk
			cross join lateral (
				select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = (case stale_walk.kind when 'lens_block' then 'block' else stale_walk.kind end) and t.from_id = stale_walk.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1
			) placed
			where (case when stale_walk.kind = 'block' and (stale_walk.id like 'lens/%') then 'lens_block' else stale_walk.kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		)
		select 1 from stale_walk stale_foot
		cross join lateral (
			select stale_lens.attributes->>'artifact_id' as recorded
			from graph_nodes stale_lens
			where stale_lens.kind = 'lens' and stale_lens.id = stale_foot.below
			offset 0
		) stale_lens
		where (case when stale_foot.kind = 'block' and (stale_foot.id like 'lens/%') then 'lens_block' else stale_foot.kind end) not in ('constraint', 'lens', 'lens_block', 'risk')
		  and stale_lens.recorded is not null
		  and (select stale_row.id::text from artifacts stale_row
		       where stale_row.ref_key = split_part(stale_foot.id, '#', 1)) is distinct from stale_lens.recorded) else false end)) and (g.from_kind = 'artifact' or g.from_id = any($3))
			union all
			select g.kind, g.from_kind, g.from_id, g.created_at, g.source_seq, null::text, null::text
			from (select case when l.block_id = '' then l.from_kind when block.ask is not null then 'ask'
				when l.from_kind = 'artifact' then 'block' else l.from_kind || '_block' end, case when l.block_id = '' then l.from_id::text else coalesce(block.ask, block.address) end,
			l.kind, (case when l.to_kind <> 'block' then l.to_kind when l.to_id like 'lens/%' then 'lens_block' when l.to_id like 'ask/%' then 'ask_block' when l.to_id like 'comment/%' then 'comment_block' else l.to_kind end), l.to_id, l.created_at, l.source_seq
			from text_links l
			left join artifacts doc on l.from_kind = 'artifact' and doc.id = l.from_id
			cross join lateral (select
				case when l.block_id <> '' then case l.from_kind when 'artifact' then doc.ref_key else l.from_kind || '/' || l.from_id end || '#' || l.block_id end,
				case when l.from_kind = 'artifact' and l.kind = 'shaped' then (
					select asked.id::text from asks asked where asked.block_artifact_id = l.from_id and block_id_key(asked.block_id) = block_id_key(l.block_id)
						and not (exists (select 1 from (select node.supertag, node.state from (select doc.ref_key || '#' || l.block_id as id offset 0) node_key join graph_nodes node on node.id = node_key.id where node.kind = 'block' offset 0) decision
		where decision.supertag = 'decision' and decision.state <> 'gone')
		or octet_length(doc.ref_key || '#' || l.block_id) > 1024 and exists (select 1 from (select doc.ref_key || '#' || l.block_id as node_id offset 0) decision_key join document_blocks decision on decision.node_id = decision_key.node_id
			where decision.type = 'decision'))) end
			offset 0) block (address, ask)
			where l.to_kind = 'issue' and l.to_id collate "C" = (select $1::text) and l.from_id = any($4::uuid[]) and (l.kind = 'mentions' or block_ref_listed(block_pointer_targets(block.address, l.kind), l.to_id))) g (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq) where /* visibility predicate: every kind */(((case when g.from_kind = 'block' and (g.from_id like 'lens/%') then 'lens_block' else g.from_kind end) not in ('constraint', 'interaction', 'lens', 'lens_block', 'refs_author_compared_test', 'refs_credential_compared_test', 'risk') or coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then (case when visible_node.kind = 'interaction' and visible_node.attributes->>'source' = 'going_runs' then coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false) and coalesce($2::jsonb @> '{"person_scope":true}'::jsonb, false) else coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($2::jsonb - 'author'::text - 'person_scope'::text), false) end) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($2::jsonb -> 'author')->>'kind', 'id', case when ($2::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($2::jsonb -> 'author')->>'id') else ($2::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case g.from_kind when 'lens_block' then 'block' else g.from_kind end) and visible_node.id = case g.from_kind when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = g.from_id) else g.from_id end), true)) and not (case when (case when g.from_kind = 'block' and (g.from_id like 'lens/%') then 'lens_block' else g.from_kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		then exists (with recursive stale_walk (kind, id, below) as (
			select (g.from_kind)::text, (g.from_id)::text, null::text
			union
			select placed.to_kind, placed.to_id, case when stale_walk.kind = 'lens' then stale_walk.id end
			from stale_walk
			cross join lateral (
				select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = (case stale_walk.kind when 'lens_block' then 'block' else stale_walk.kind end) and t.from_id = stale_walk.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1
			) placed
			where (case when stale_walk.kind = 'block' and (stale_walk.id like 'lens/%') then 'lens_block' else stale_walk.kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		)
		select 1 from stale_walk stale_foot
		cross join lateral (
			select stale_lens.attributes->>'artifact_id' as recorded
			from graph_nodes stale_lens
			where stale_lens.kind = 'lens' and stale_lens.id = stale_foot.below
			offset 0
		) stale_lens
		where (case when stale_foot.kind = 'block' and (stale_foot.id like 'lens/%') then 'lens_block' else stale_foot.kind end) not in ('constraint', 'lens', 'lens_block', 'risk')
		  and stale_lens.recorded is not null
		  and (select stale_row.id::text from artifacts stale_row
		       where stale_row.ref_key = split_part(stale_foot.id, '#', 1)) is distinct from stale_lens.recorded) else false end)) and (g.from_kind = 'artifact' or g.from_id = any($3))) as held (kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind))
		as e (kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind) where true and (case e.other_kind
			when 'artifact' then exists (select 1 from artifacts source_document where source_document.id = (case when pg_input_is_valid(e.other_id, 'uuid') then (e.other_id)::uuid end) and /* project access: DocumentClause */ coalesce((case when source_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (source_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(array['session:' || source_document.session_id])
				or ('session:' || ($5::jsonb->>'session')) = any(array['session:' || source_document.session_id])
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || source_document.session_id]), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(array['session:' || source_document.session_id]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || source_document.session_id]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(array['session:' || source_document.session_id]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(array['session:' || source_document.session_id]), false) or exists (
						select 1 from unnest(array['session:' || source_document.session_id]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) end), false) offset 0)
			when 'ask' then exists (select 1 from asks source_item where source_item.id = (case when pg_input_is_valid(e.other_id, 'uuid') then (e.other_id)::uuid end) and /* project access: ItemClause */ coalesce((case when source_item.issue_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (split_part(source_item.issue_key, '-', 1))), false)
		else exists (select 1 from artifacts owner_document where owner_document.id = source_item.artifact_id
			and /* project access: DocumentClause */ coalesce((case when owner_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (owner_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id])
				or ('session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id])
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || owner_document.session_id]), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(array['session:' || owner_document.session_id]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || owner_document.session_id]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id]), false) or exists (
						select 1 from unnest(array['session:' || owner_document.session_id]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) end), false) offset 0) end), false) offset 0)
			when 'ask_block' then exists (select 1 from ask_blocks source_block
			join asks source_item on source_item.id = source_block.ask_id
			where source_block.node_id = e.other_id and /* project access: ItemClause */ coalesce((case when source_item.issue_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (split_part(source_item.issue_key, '-', 1))), false)
		else exists (select 1 from artifacts owner_document where owner_document.id = source_item.artifact_id
			and /* project access: DocumentClause */ coalesce((case when owner_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (owner_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id])
				or ('session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id])
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || owner_document.session_id]), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(array['session:' || owner_document.session_id]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || owner_document.session_id]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id]), false) or exists (
						select 1 from unnest(array['session:' || owner_document.session_id]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) end), false) offset 0) end), false) offset 0)
			when 'block' then exists (select 1 from artifacts source_document where source_document.ref_key = split_part(e.other_id, '#', 1) and /* project access: DocumentClause */ coalesce((case when source_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (source_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(array['session:' || source_document.session_id])
				or ('session:' || ($5::jsonb->>'session')) = any(array['session:' || source_document.session_id])
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || source_document.session_id]), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(array['session:' || source_document.session_id]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || source_document.session_id]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(array['session:' || source_document.session_id]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(array['session:' || source_document.session_id]), false) or exists (
						select 1 from unnest(array['session:' || source_document.session_id]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) end), false) offset 0)
			when 'comment' then exists (select 1 from comments source_item where source_item.id = (case when pg_input_is_valid(e.other_id, 'uuid') then (e.other_id)::uuid end) and /* project access: CommentClause */ coalesce((case when source_item.issue_key is null and source_item.artifact_id is null
		then (((coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false)) or (select /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(stated.parties)
				or ('session:' || ($5::jsonb->>'session')) = any(stated.parties)
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(stated.parties), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(stated.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(stated.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(stated.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(stated.parties), false) or exists (
						select 1 from unnest(stated.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) from (select /* project access: CommentPartiesSQL */ (select case when not (select public.dispatch_privacy_active() or public.dispatch_may_hide()) then held.parties
			else held.parties || array(
				select distinct stands.party
				from (values (coalesce(nullif(direct_post.author->'act'->>'session', ''), case when direct_post.author->>'kind' = 'session' then nullif(direct_post.author->>'id', '') end), true, true),
					(coalesce(nullif(direct_root.author->'act'->>'session', ''), case when direct_root.author->>'kind' = 'session' then nullif(direct_root.author->>'id', '') end), true, false),
					(direct_root.direct_session_id, false, true)) named(session, wrote, reads)
				cross join lateral (values ('session:' || named.session, named.wrote), ('reader:session:' || named.session, named.reads)) stands(party, holds)
				where named.session is not null and stands.holds and stands.party <> all(held.parties)
				order by stands.party) end
		from comments direct_post
		join comments direct_root on direct_root.id = case when direct_post.reply_to is null then direct_post.id else direct_post.reply_to end
		cross join lateral (select array_remove(array[
			case
				when direct_root.author->>'kind' = 'user' and coalesce(direct_root.author->>'id', '') <> ''
					then 'person:' || translate(btrim(direct_root.author->>'id', '	
                  　'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
				when direct_root.author->>'kind' = 'session' and coalesce(direct_root.author->>'id', '') <> ''
					then 'session:' || (direct_root.author->>'id')
				when coalesce(direct_root.author->>'owner', '') <> ''
					then 'person:' || translate(btrim(direct_root.author->>'owner', '	
                  　'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
			end,
			'session:' || direct_root.direct_session_id], null) as parties) held
		where direct_post.id = (source_item.id))::text[] as parties offset 0) stated)) and /* project access: DirectProjectClause */ coalesce((coalesce(($5::jsonb->>'open')::boolean, false) or not exists (
		select from comments placed
		where placed.id = (source_item.id) and placed.project_key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (placed.project_key)), false)
		offset 0)), false))
		else /* project access: ItemClause */ coalesce((case when source_item.issue_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (split_part(source_item.issue_key, '-', 1))), false)
		else exists (select 1 from artifacts owner_document where owner_document.id = source_item.artifact_id
			and /* project access: DocumentClause */ coalesce((case when owner_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (owner_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id])
				or ('session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id])
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || owner_document.session_id]), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(array['session:' || owner_document.session_id]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || owner_document.session_id]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id]), false) or exists (
						select 1 from unnest(array['session:' || owner_document.session_id]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) end), false) offset 0) end), false) end), false) offset 0)
			when 'comment_block' then exists (select 1 from comment_blocks source_block
			join comments source_item on source_item.id = source_block.comment_id
			where source_block.node_id = e.other_id and /* project access: CommentClause */ coalesce((case when source_item.issue_key is null and source_item.artifact_id is null
		then (((coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false)) or (select /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(stated.parties)
				or ('session:' || ($5::jsonb->>'session')) = any(stated.parties)
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(stated.parties), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(stated.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(stated.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(stated.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(stated.parties), false) or exists (
						select 1 from unnest(stated.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) from (select /* project access: CommentPartiesSQL */ (select case when not (select public.dispatch_privacy_active() or public.dispatch_may_hide()) then held.parties
			else held.parties || array(
				select distinct stands.party
				from (values (coalesce(nullif(direct_post.author->'act'->>'session', ''), case when direct_post.author->>'kind' = 'session' then nullif(direct_post.author->>'id', '') end), true, true),
					(coalesce(nullif(direct_root.author->'act'->>'session', ''), case when direct_root.author->>'kind' = 'session' then nullif(direct_root.author->>'id', '') end), true, false),
					(direct_root.direct_session_id, false, true)) named(session, wrote, reads)
				cross join lateral (values ('session:' || named.session, named.wrote), ('reader:session:' || named.session, named.reads)) stands(party, holds)
				where named.session is not null and stands.holds and stands.party <> all(held.parties)
				order by stands.party) end
		from comments direct_post
		join comments direct_root on direct_root.id = case when direct_post.reply_to is null then direct_post.id else direct_post.reply_to end
		cross join lateral (select array_remove(array[
			case
				when direct_root.author->>'kind' = 'user' and coalesce(direct_root.author->>'id', '') <> ''
					then 'person:' || translate(btrim(direct_root.author->>'id', '	
                  　'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
				when direct_root.author->>'kind' = 'session' and coalesce(direct_root.author->>'id', '') <> ''
					then 'session:' || (direct_root.author->>'id')
				when coalesce(direct_root.author->>'owner', '') <> ''
					then 'person:' || translate(btrim(direct_root.author->>'owner', '	
                  　'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
			end,
			'session:' || direct_root.direct_session_id], null) as parties) held
		where direct_post.id = (source_item.id))::text[] as parties offset 0) stated)) and /* project access: DirectProjectClause */ coalesce((coalesce(($5::jsonb->>'open')::boolean, false) or not exists (
		select from comments placed
		where placed.id = (source_item.id) and placed.project_key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (placed.project_key)), false)
		offset 0)), false))
		else /* project access: ItemClause */ coalesce((case when source_item.issue_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (split_part(source_item.issue_key, '-', 1))), false)
		else exists (select 1 from artifacts owner_document where owner_document.id = source_item.artifact_id
			and /* project access: DocumentClause */ coalesce((case when owner_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (owner_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id])
				or ('session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id])
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || owner_document.session_id]), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(array['session:' || owner_document.session_id]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || owner_document.session_id]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id]), false) or exists (
						select 1 from unnest(array['session:' || owner_document.session_id]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) end), false) offset 0) end), false) end), false) offset 0)
			when 'component' then exists (select 1 from components source_component
			where source_component.project_key = split_part(e.other_id, '/', 1)
			and source_component.project_key || '/' || source_component.id = e.other_id
			and /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (source_component.project_key)), false) offset 0)
			when 'constraint' then exists (select 1 from graph_nodes source_node
			where source_node.kind = 'constraint' and source_node.id = e.other_id
			and /* project access: StoreNodeClause */ coalesce((case when source_node.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (source_node.project_key)), false)
		when coalesce(cardinality(source_node.parties), 0) > 0 then /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(source_node.parties)
				or ('session:' || ($5::jsonb->>'session')) = any(source_node.parties)
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(source_node.parties), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(source_node.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(source_node.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(source_node.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(source_node.parties), false) or exists (
						select 1 from unnest(source_node.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false)
		when source_node.kind = 'interaction' then ($5::jsonb->>'private' = 'false' and coalesce(($5::jsonb->>'open')::boolean, false) or coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'own_sign_in')::boolean, false)
			or source_node.made_by->>'kind' = 'session' and source_node.made_by->>'id' = $5::jsonb->>'session'
				and not /* project access: MissesListedProjectClause */ coalesce((not coalesce(($5::jsonb->>'all')::boolean, false) and public.dispatch_projects_unseen(array(select jsonb_array_elements_text(
		coalesce(nullif($5::jsonb->'issued', 'null'), nullif($5::jsonb->'lists', 'null')))),
		array(select jsonb_array_elements_text($5::jsonb->'sees')))), false))
		else true end), false)
			and (source_node.project_key is not null or coalesce(cardinality(source_node.parties), 0) > 0
				or not exists (select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = source_node.kind and t.from_id = source_node.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1)
				or /* project access: EveryProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (select
		public.dispatch_projects_cover_all(array(select jsonb_array_elements_text($5::jsonb->'sees'))))), false)) offset 0)
			when 'interaction' then exists (select 1 from graph_nodes source_node
			where source_node.kind = 'interaction' and source_node.id = e.other_id
			and /* project access: StoreNodeClause */ coalesce((case when source_node.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (source_node.project_key)), false)
		when coalesce(cardinality(source_node.parties), 0) > 0 then /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(source_node.parties)
				or ('session:' || ($5::jsonb->>'session')) = any(source_node.parties)
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(source_node.parties), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(source_node.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(source_node.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(source_node.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(source_node.parties), false) or exists (
						select 1 from unnest(source_node.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false)
		when source_node.kind = 'interaction' then ($5::jsonb->>'private' = 'false' and coalesce(($5::jsonb->>'open')::boolean, false) or coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'own_sign_in')::boolean, false)
			or source_node.made_by->>'kind' = 'session' and source_node.made_by->>'id' = $5::jsonb->>'session'
				and not /* project access: MissesListedProjectClause */ coalesce((not coalesce(($5::jsonb->>'all')::boolean, false) and public.dispatch_projects_unseen(array(select jsonb_array_elements_text(
		coalesce(nullif($5::jsonb->'issued', 'null'), nullif($5::jsonb->'lists', 'null')))),
		array(select jsonb_array_elements_text($5::jsonb->'sees')))), false))
		else true end), false)
			and (source_node.project_key is not null or coalesce(cardinality(source_node.parties), 0) > 0
				or not exists (select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = source_node.kind and t.from_id = source_node.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1)
				or /* project access: EveryProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (select
		public.dispatch_projects_cover_all(array(select jsonb_array_elements_text($5::jsonb->'sees'))))), false)) offset 0)
			when 'issue' then /* project access: IssueProjectClause */ coalesce(/* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? ((select clause_issue.project_key from issues clause_issue where clause_issue.key = e.other_id))), false), false)
			when 'lens' then exists (select 1 from graph_nodes source_node
			where source_node.kind = 'lens' and source_node.id = e.other_id
			and /* project access: StoreNodeClause */ coalesce((case when source_node.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (source_node.project_key)), false)
		when coalesce(cardinality(source_node.parties), 0) > 0 then /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(source_node.parties)
				or ('session:' || ($5::jsonb->>'session')) = any(source_node.parties)
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(source_node.parties), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(source_node.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(source_node.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(source_node.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(source_node.parties), false) or exists (
						select 1 from unnest(source_node.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false)
		when source_node.kind = 'interaction' then ($5::jsonb->>'private' = 'false' and coalesce(($5::jsonb->>'open')::boolean, false) or coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'own_sign_in')::boolean, false)
			or source_node.made_by->>'kind' = 'session' and source_node.made_by->>'id' = $5::jsonb->>'session'
				and not /* project access: MissesListedProjectClause */ coalesce((not coalesce(($5::jsonb->>'all')::boolean, false) and public.dispatch_projects_unseen(array(select jsonb_array_elements_text(
		coalesce(nullif($5::jsonb->'issued', 'null'), nullif($5::jsonb->'lists', 'null')))),
		array(select jsonb_array_elements_text($5::jsonb->'sees')))), false))
		else true end), false)
			and (source_node.project_key is not null or coalesce(cardinality(source_node.parties), 0) > 0
				or not exists (select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = source_node.kind and t.from_id = source_node.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1)
				or /* project access: EveryProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (select
		public.dispatch_projects_cover_all(array(select jsonb_array_elements_text($5::jsonb->'sees'))))), false)) offset 0)
			when 'lens_block' then exists (select 1 from graph_nodes source_node
			where source_node.kind = 'block' and source_node.id = e.other_id
			and /* project access: StoreNodeClause */ coalesce((case when source_node.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (source_node.project_key)), false)
		when coalesce(cardinality(source_node.parties), 0) > 0 then /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(source_node.parties)
				or ('session:' || ($5::jsonb->>'session')) = any(source_node.parties)
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(source_node.parties), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(source_node.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(source_node.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(source_node.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(source_node.parties), false) or exists (
						select 1 from unnest(source_node.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false)
		when source_node.kind = 'interaction' then ($5::jsonb->>'private' = 'false' and coalesce(($5::jsonb->>'open')::boolean, false) or coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'own_sign_in')::boolean, false)
			or source_node.made_by->>'kind' = 'session' and source_node.made_by->>'id' = $5::jsonb->>'session'
				and not /* project access: MissesListedProjectClause */ coalesce((not coalesce(($5::jsonb->>'all')::boolean, false) and public.dispatch_projects_unseen(array(select jsonb_array_elements_text(
		coalesce(nullif($5::jsonb->'issued', 'null'), nullif($5::jsonb->'lists', 'null')))),
		array(select jsonb_array_elements_text($5::jsonb->'sees')))), false))
		else true end), false)
			and (source_node.project_key is not null or coalesce(cardinality(source_node.parties), 0) > 0
				or not exists (select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = source_node.kind and t.from_id = source_node.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1)
				or /* project access: EveryProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (select
		public.dispatch_projects_cover_all(array(select jsonb_array_elements_text($5::jsonb->'sees'))))), false)) offset 0)
			when 'lens_kind' then true
			when 'message' then exists (select 1 from comments source_item where source_item.id = (case when pg_input_is_valid(e.other_id, 'uuid') then (e.other_id)::uuid end) and /* project access: CommentClause */ coalesce((case when source_item.issue_key is null and source_item.artifact_id is null
		then (((coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false)) or (select /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(stated.parties)
				or ('session:' || ($5::jsonb->>'session')) = any(stated.parties)
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(stated.parties), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(stated.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(stated.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(stated.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(stated.parties), false) or exists (
						select 1 from unnest(stated.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) from (select /* project access: CommentPartiesSQL */ (select case when not (select public.dispatch_privacy_active() or public.dispatch_may_hide()) then held.parties
			else held.parties || array(
				select distinct stands.party
				from (values (coalesce(nullif(direct_post.author->'act'->>'session', ''), case when direct_post.author->>'kind' = 'session' then nullif(direct_post.author->>'id', '') end), true, true),
					(coalesce(nullif(direct_root.author->'act'->>'session', ''), case when direct_root.author->>'kind' = 'session' then nullif(direct_root.author->>'id', '') end), true, false),
					(direct_root.direct_session_id, false, true)) named(session, wrote, reads)
				cross join lateral (values ('session:' || named.session, named.wrote), ('reader:session:' || named.session, named.reads)) stands(party, holds)
				where named.session is not null and stands.holds and stands.party <> all(held.parties)
				order by stands.party) end
		from comments direct_post
		join comments direct_root on direct_root.id = case when direct_post.reply_to is null then direct_post.id else direct_post.reply_to end
		cross join lateral (select array_remove(array[
			case
				when direct_root.author->>'kind' = 'user' and coalesce(direct_root.author->>'id', '') <> ''
					then 'person:' || translate(btrim(direct_root.author->>'id', '	
                  　'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
				when direct_root.author->>'kind' = 'session' and coalesce(direct_root.author->>'id', '') <> ''
					then 'session:' || (direct_root.author->>'id')
				when coalesce(direct_root.author->>'owner', '') <> ''
					then 'person:' || translate(btrim(direct_root.author->>'owner', '	
                  　'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
			end,
			'session:' || direct_root.direct_session_id], null) as parties) held
		where direct_post.id = (source_item.id))::text[] as parties offset 0) stated)) and /* project access: DirectProjectClause */ coalesce((coalesce(($5::jsonb->>'open')::boolean, false) or not exists (
		select from comments placed
		where placed.id = (source_item.id) and placed.project_key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (placed.project_key)), false)
		offset 0)), false))
		else /* project access: ItemClause */ coalesce((case when source_item.issue_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (split_part(source_item.issue_key, '-', 1))), false)
		else exists (select 1 from artifacts owner_document where owner_document.id = source_item.artifact_id
			and /* project access: DocumentClause */ coalesce((case when owner_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (owner_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id])
				or ('session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id])
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || owner_document.session_id]), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(array['session:' || owner_document.session_id]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || owner_document.session_id]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id]), false) or exists (
						select 1 from unnest(array['session:' || owner_document.session_id]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) end), false) offset 0) end), false) end), false) offset 0)
			when 'message_block' then exists (select 1 from comment_blocks source_block
			join comments source_item on source_item.id = source_block.comment_id
			where source_block.node_id = 'comment/' || substr(e.other_id, 9) and /* project access: CommentClause */ coalesce((case when source_item.issue_key is null and source_item.artifact_id is null
		then (((coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false)) or (select /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(stated.parties)
				or ('session:' || ($5::jsonb->>'session')) = any(stated.parties)
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(stated.parties), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(stated.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(stated.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(stated.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(stated.parties), false) or exists (
						select 1 from unnest(stated.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) from (select /* project access: CommentPartiesSQL */ (select case when not (select public.dispatch_privacy_active() or public.dispatch_may_hide()) then held.parties
			else held.parties || array(
				select distinct stands.party
				from (values (coalesce(nullif(direct_post.author->'act'->>'session', ''), case when direct_post.author->>'kind' = 'session' then nullif(direct_post.author->>'id', '') end), true, true),
					(coalesce(nullif(direct_root.author->'act'->>'session', ''), case when direct_root.author->>'kind' = 'session' then nullif(direct_root.author->>'id', '') end), true, false),
					(direct_root.direct_session_id, false, true)) named(session, wrote, reads)
				cross join lateral (values ('session:' || named.session, named.wrote), ('reader:session:' || named.session, named.reads)) stands(party, holds)
				where named.session is not null and stands.holds and stands.party <> all(held.parties)
				order by stands.party) end
		from comments direct_post
		join comments direct_root on direct_root.id = case when direct_post.reply_to is null then direct_post.id else direct_post.reply_to end
		cross join lateral (select array_remove(array[
			case
				when direct_root.author->>'kind' = 'user' and coalesce(direct_root.author->>'id', '') <> ''
					then 'person:' || translate(btrim(direct_root.author->>'id', '	
                  　'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
				when direct_root.author->>'kind' = 'session' and coalesce(direct_root.author->>'id', '') <> ''
					then 'session:' || (direct_root.author->>'id')
				when coalesce(direct_root.author->>'owner', '') <> ''
					then 'person:' || translate(btrim(direct_root.author->>'owner', '	
                  　'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
			end,
			'session:' || direct_root.direct_session_id], null) as parties) held
		where direct_post.id = (source_item.id))::text[] as parties offset 0) stated)) and /* project access: DirectProjectClause */ coalesce((coalesce(($5::jsonb->>'open')::boolean, false) or not exists (
		select from comments placed
		where placed.id = (source_item.id) and placed.project_key is not null and not /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (placed.project_key)), false)
		offset 0)), false))
		else /* project access: ItemClause */ coalesce((case when source_item.issue_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (split_part(source_item.issue_key, '-', 1))), false)
		else exists (select 1 from artifacts owner_document where owner_document.id = source_item.artifact_id
			and /* project access: DocumentClause */ coalesce((case when owner_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (owner_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id])
				or ('session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id])
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || owner_document.session_id]), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(array['session:' || owner_document.session_id]) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || owner_document.session_id]) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(array['session:' || owner_document.session_id]), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(array['session:' || owner_document.session_id]), false) or exists (
						select 1 from unnest(array['session:' || owner_document.session_id]) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false) end), false) offset 0) end), false) end), false) offset 0)
			when 'page' then (case when starts_with(e.other_id, 'role/') then /* project access: RoleClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or (((coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false)) or not exists (
				select from unnest((select array[substring(claim.role from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$'), translate(substring(regexp_replace(claim.role, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'), translate(substring(regexp_replace(claim.role, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')] from (select (substr(e.other_id, 6)) as role) claim)) named(key)
				where not /* project access: RoleProjectClause */ coalesce(((coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false)) or not /* project access: HiddenProjectClause */ coalesce((case when coalesce(($5::jsonb->>'open')::boolean, false) then /* project access: HiddenPrivateProjectClause */ coalesce((not coalesce(($5::jsonb->>'all')::boolean, false) and
		public.dispatch_project_hidden_private((named.key), array(select jsonb_array_elements_text($5::jsonb->'sees')))), false)
		else (not coalesce(($5::jsonb->>'all')::boolean, false) and public.dispatch_projects_unseen(array[named.key],
		array(select jsonb_array_elements_text($5::jsonb->'sees')))) end), false)), false) offset 0))
			and ((coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or not public.dispatch_role_held_hidden((substr(e.other_id, 6)), $5::jsonb))) or exists (
			select 1 from graph_tuples holder
			where holder.from_kind = 'role' and holder.from_id = (substr(e.other_id, 6)) and holder.kind = 'held_by'
				and holder.to_kind = 'session' and holder.asserted
				and not exists (
					select 1 from graph_tuples later
					where later.from_kind = holder.from_kind and later.from_id = holder.from_id
						and later.kind = holder.kind and later.to_kind = holder.to_kind
						and later.to_id = holder.to_id and later.seq > holder.seq
					offset 0)
				and /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (holder.to_id) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((holder.to_id), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)
				and (coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false)
					or (public.dispatch_session_of_another(holder.to_id, '') and not public.dispatch_session_of_another(holder.to_id, coalesce($5::jsonb->>'person', ''))))
			offset 0) or not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
				select from unnest((select array[substring(claim.role from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$'), translate(substring(regexp_replace(claim.role, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'), translate(substring(regexp_replace(claim.role, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')] from (select (substr(e.other_id, 6)) as role) claim)) named(key) where /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (named.key)), false) offset 0)))), false)
			when starts_with(e.other_id, 'session/') then /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(e.other_id, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(e.other_id, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)
			else false end)
			when 'person' then /* project access: PersonClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false) or (e.other_id) = $5::jsonb->>'person'
		or exists (
			select 1 from jsonb_array_elements_text($5::jsonb->'sees') as sees (key)
			join projects seen on seen.key = sees.key
			where /* project access: PersonSeesProjectSQL */ (seen.owner = (e.other_id)
		or exists (
			select 1 from project_access listed
			where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = (e.other_id)
			offset 0)
		or exists (
			select 1
			from project_access listed
			join access_group_members member on member.group_name = listed.principal
			where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = (e.other_id)
			offset 0)
		or (seen.visibility = 'public' and (select person_kind.member_kind from people person_kind where person_kind.email = (e.other_id)) = 'full'))
			offset 0)), false)
			when 'result' then exists (select 1 from check_results source_result where source_result.id = (case when pg_input_is_valid(e.other_id, 'uuid') then (e.other_id)::uuid end) and /* project access: ResultClause */ coalesce(/* project access: IssueProjectClause */ coalesce(/* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? ((select clause_issue.project_key from issues clause_issue where clause_issue.key = source_result.issue_key))), false), false) and (source_result.check_issue_key is null or /* project access: IssueProjectClause */ coalesce(/* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? ((select clause_issue.project_key from issues clause_issue where clause_issue.key = source_result.check_issue_key))), false), false)), false) offset 0)
			when 'risk' then exists (select 1 from graph_nodes source_node
			where source_node.kind = 'risk' and source_node.id = e.other_id
			and /* project access: StoreNodeClause */ coalesce((case when source_node.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (source_node.project_key)), false)
		when coalesce(cardinality(source_node.parties), 0) > 0 then /* project access: PartyClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or ((('person:' || ($5::jsonb->>'person')) = any(source_node.parties)
				or ('session:' || ($5::jsonb->>'session')) = any(source_node.parties)
				or (coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or coalesce(cardinality(source_node.parties), 0) > 0))
				or (not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
					select 1 from unnest(source_node.parties) party
					where party like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(source_node.parties) party
				where party like 'session:%'
					and not coalesce(party <> ('session:' || ($5::jsonb->>'session')) and ('reader:session:' || ($5::jsonb->>'session')) = any(source_node.parties), false)
					and not (/* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $5::jsonb)), false) and (coalesce(($5::jsonb->>'open')::boolean, false) or /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)))
					and not (not coalesce(($5::jsonb->>'open')::boolean, false) and (coalesce(('person:' || ($5::jsonb->>'person')) = any(source_node.parties), false) or exists (
						select 1 from unnest(source_node.parties) own
						where own like 'session:%' and own <> party and /* project access: SessionContentClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (substr(own, 9)) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(own, 9)), $5::jsonb)), false)
						offset 0)) and /* project access: AddressedSessionClause */ coalesce((not coalesce(($5::jsonb->>'open')::boolean, false) and session_addressed_visible((substr(party, 9)), $5::jsonb)), false))
				offset 0))), false)
		when source_node.kind = 'interaction' then ($5::jsonb->>'private' = 'false' and coalesce(($5::jsonb->>'open')::boolean, false) or coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'own_sign_in')::boolean, false)
			or source_node.made_by->>'kind' = 'session' and source_node.made_by->>'id' = $5::jsonb->>'session'
				and not /* project access: MissesListedProjectClause */ coalesce((not coalesce(($5::jsonb->>'all')::boolean, false) and public.dispatch_projects_unseen(array(select jsonb_array_elements_text(
		coalesce(nullif($5::jsonb->'issued', 'null'), nullif($5::jsonb->'lists', 'null')))),
		array(select jsonb_array_elements_text($5::jsonb->'sees')))), false))
		else true end), false)
			and (source_node.project_key is not null or coalesce(cardinality(source_node.parties), 0) > 0
				or not exists (select newest.to_kind, newest.to_id from (
					select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = source_node.kind and t.from_id = source_node.id and t.kind = 'part_of'
						and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
				) newest
				where newest.asserted
				order by newest.to_kind, newest.to_id
				limit 1)
				or /* project access: EveryProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (select
		public.dispatch_projects_cover_all(array(select jsonb_array_elements_text($5::jsonb->'sees'))))), false)) offset 0)
			when 'role' then /* project access: RoleClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false)
		or (((coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false)) or not exists (
				select from unnest((select array[substring(claim.role from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$'), translate(substring(regexp_replace(claim.role, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'), translate(substring(regexp_replace(claim.role, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')] from (select (e.other_id) as role) claim)) named(key)
				where not /* project access: RoleProjectClause */ coalesce(((coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false)) or not /* project access: HiddenProjectClause */ coalesce((case when coalesce(($5::jsonb->>'open')::boolean, false) then /* project access: HiddenPrivateProjectClause */ coalesce((not coalesce(($5::jsonb->>'all')::boolean, false) and
		public.dispatch_project_hidden_private((named.key), array(select jsonb_array_elements_text($5::jsonb->'sees')))), false)
		else (not coalesce(($5::jsonb->>'all')::boolean, false) and public.dispatch_projects_unseen(array[named.key],
		array(select jsonb_array_elements_text($5::jsonb->'sees')))) end), false)), false) offset 0))
			and ((coalesce(($5::jsonb->>'open')::boolean, false) and (not coalesce(($5::jsonb->>'private')::boolean, false) or not public.dispatch_role_held_hidden((e.other_id), $5::jsonb))) or exists (
			select 1 from graph_tuples holder
			where holder.from_kind = 'role' and holder.from_id = (e.other_id) and holder.kind = 'held_by'
				and holder.to_kind = 'session' and holder.asserted
				and not exists (
					select 1 from graph_tuples later
					where later.from_kind = holder.from_kind and later.from_id = holder.from_id
						and later.kind = holder.kind and later.to_kind = holder.to_kind
						and later.to_id = holder.to_id and later.seq > holder.seq
					offset 0)
				and /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (holder.to_id) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((holder.to_id), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)
				and (coalesce(($5::jsonb->>'all')::boolean, false) or coalesce(($5::jsonb->>'open')::boolean, false)
					or (public.dispatch_session_of_another(holder.to_id, '') and not public.dispatch_session_of_another(holder.to_id, coalesce($5::jsonb->>'person', ''))))
			offset 0) or not coalesce(($5::jsonb->>'open')::boolean, false) and exists (
				select from unnest((select array[substring(claim.role from '^([A-Z][A-Z0-9]{1,9})\.[^.]+$'), translate(substring(regexp_replace(claim.role, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'), translate(substring(regexp_replace(claim.role, '^(?:_|[A-Z][A-Z0-9]{1,9})\.([^.]+)$', '\1') from '^legion-[a-z0-9]+-([a-z][a-z0-9]{1,9})-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')] from (select (e.other_id) as role) claim)) named(key) where /* project access: ProjectClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or ($5::jsonb->'sees') ? (named.key)), false) offset 0)))), false)
			when 'session' then /* project access: SessionClause */ coalesce((coalesce(($5::jsonb->>'all')::boolean, false) or (e.other_id) = $5::jsonb->>'session'
		or (coalesce(($5::jsonb->>'open')::boolean, false) and not coalesce(($5::jsonb->>'private')::boolean, false))
		or session_clause_visible((e.other_id), $5::jsonb,
			case when coalesce(($5::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false)
			else false end) and kind = any($6) and other_kind = any($7) and other_id = any($8) and kind || ' ' || other_kind || ' ' || other_id = any($9) order by created_at desc, kind, other_kind, other_id, at_block