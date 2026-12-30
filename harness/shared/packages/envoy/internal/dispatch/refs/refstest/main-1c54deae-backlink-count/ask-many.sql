select to_id, count(*)::int from (select r.to_id from (select r.to_id, r.from_kind, r.from_id from refs r
			where r.to_kind = 'ask' and r.to_id = any($1) and r.from_kind = any($2) and not (r.kind = any($4))
			and not (r.kind = 'mentions' and ((r.from_kind = 'artifact' and exists (
		select 1 from block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.artifact_id::text = r.from_id)) or (r.from_kind = 'comment' and exists (
		select 1 from comment_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.comment_id::text = r.from_id)) or (r.from_kind = 'message' and exists (
		select 1 from message_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.message_id::text = r.from_id)) or (r.from_kind = 'ask' and exists (
		select 1 from ask_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.ask_id::text = r.from_id))))
			offset 0) r where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($3::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case r.from_kind when 'lens_block' then 'block' else r.from_kind end) and visible_node.id = case r.from_kind when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = r.from_id) else r.from_id end), true)) union all select r.to_id from block_refs r
			where r.to_kind = 'ask' and r.to_id = any($1) and (r.to_types is null or block_ref_listed(r.to_types, r.to_id))
			and r.node_kind is null and not (r.kind = any($4)) and /* visibility predicate: block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'block' and visible_node.id = r.from_node), true) and true) union all select edge.to_id from (
		with related as materialized (select r.to_id, r.from_id, r.kind from (select distinct on (t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C") t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted
			from graph_tuples t
			where t.to_kind = 'ask' and t.to_id = any($1) and t.from_kind = 'block' collate "C" and t.kind <> 'in_document' and t.kind <> 'part_of' and not (t.kind = any($4))
			order by t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C", t.seq desc) r where r.asserted and (r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_id, r.kind), r.to_id)))
		select side.to_id, bool_or(side.stated) and bool_or(side.carried) as stands,
			bool_or(bool_or(side.live)) over (partition by side.from_id collate "C") as live
		from (
			select related.to_id, related.from_id, related.kind, true as stated, false as carried, false as live
			from related
			union all
			select projected.to_id, projected.node_address, projected.kind, false, true, false
			from block_refs projected
			where projected.to_kind = 'ask' and projected.to_id = any($1)
				and projected.node_kind = 'block'
			union all
			select null, live.id, null, false, false, true
			from graph_nodes live
			where live.kind = 'block' and live.id = any (array(select related.from_id from related))
				and live.state <> 'gone' and /* visibility predicate: block */((live.visibility <> 'author' or coalesce(case
		when coalesce(live.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'owner') else live.made_by->>'owner' end)
		when live.made_by->>'kind' = 'user' and coalesce(live.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'id', '') <> ''
		     and (coalesce(live.made_by->>'kind', '') <> 'session' or live.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(live.made_by->>'kind', ''), 'id', case when coalesce(live.made_by->>'kind', '') = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(live.made_by->>'service') else live.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)) and true)
		) side
		group by side.from_id collate "C", side.to_id, side.kind
	) edge where edge.stands and edge.live union all select r.to_id from comment_block_refs r join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
			where r.to_kind = 'ask' and r.to_id = any($1) and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: comment_block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'comment_block' and visible_node.id = r.from_node), true) and true) union all select r.to_id from message_block_refs r join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
			where r.to_kind = 'ask' and r.to_id = any($1) and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: message_block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message_block' and visible_node.id = r.from_node), true) and true) union all select r.to_id from ask_block_refs r join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
			where r.to_kind = 'ask' and r.to_id = any($1) and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: ask_block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask_block' and visible_node.id = r.from_node), true) and true) union all select part.ask_id::text from ask_blocks part cross join lateral (select r.to_id, r.from_kind, r.from_id from refs r
			where r.to_kind = 'ask_block' and r.to_id = part.node_id and r.from_kind = any($2) and not (r.kind = any($4))
			and not (r.kind = 'mentions' and ((r.from_kind = 'artifact' and exists (
		select 1 from block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.artifact_id::text = r.from_id)) or (r.from_kind = 'comment' and exists (
		select 1 from comment_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.comment_id::text = r.from_id)) or (r.from_kind = 'message' and exists (
		select 1 from message_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.message_id::text = r.from_id)) or (r.from_kind = 'ask' and exists (
		select 1 from ask_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.ask_id::text = r.from_id))))
			offset 0) r where part.ask_id::text = any($1) and part.position is not null and /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($3::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case r.from_kind when 'lens_block' then 'block' else r.from_kind end) and visible_node.id = case r.from_kind when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = r.from_id) else r.from_id end), true)) union all select part.ask_id::text from block_refs r join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and (r.to_types is null or block_ref_listed(r.to_types, r.to_id))
			and r.node_kind is null and not (r.kind = any($4)) and /* visibility predicate: block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'block' and visible_node.id = r.from_node), true) and true) union all select part.ask_id::text from ask_blocks part cross join lateral (select distinct on (t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C") t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted
			from graph_tuples t
			where t.to_kind = 'ask_block' and t.to_id = part.node_id and t.from_kind = 'block' collate "C" and t.kind <> 'in_document' and t.kind <> 'part_of' and not (t.kind = any($4))
			order by t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C", t.seq desc) r where part.ask_id::text = any($1) and part.position is not null and r.asserted and (r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_id, r.kind), r.to_id)) and exists (select 1 from block_refs projected
		where projected.node_kind = 'block' and projected.node_address = r.from_id
			and projected.kind = r.kind and projected.to_kind = r.to_kind
			and projected.to_id = r.to_id) and exists (select 1 from graph_nodes live
		where live.kind = 'block' and live.id = r.from_id and live.state <> 'gone'
			and /* visibility predicate: block */((live.visibility <> 'author' or coalesce(case
		when coalesce(live.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'owner') else live.made_by->>'owner' end)
		when live.made_by->>'kind' = 'user' and coalesce(live.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'id', '') <> ''
		     and (coalesce(live.made_by->>'kind', '') <> 'session' or live.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(live.made_by->>'kind', ''), 'id', case when coalesce(live.made_by->>'kind', '') = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(live.made_by->>'service') else live.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)) and true)
		offset 0) union all select part.ask_id::text from comment_block_refs r join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: comment_block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'comment_block' and visible_node.id = r.from_node), true) and true) union all select part.ask_id::text from message_block_refs r join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: message_block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message_block' and visible_node.id = r.from_node), true) and true) union all select part.ask_id::text from ask_block_refs r join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: ask_block */(coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask_block' and visible_node.id = r.from_node), true) and true)) edge (to_id) group by to_id