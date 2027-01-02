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
		as e (kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind) where true and kind = any($5) and other_kind = any($6) and other_id = any($7) and kind || ' ' || other_kind || ' ' || other_id = any($8) order by created_at desc, kind, other_kind, other_id, at_block