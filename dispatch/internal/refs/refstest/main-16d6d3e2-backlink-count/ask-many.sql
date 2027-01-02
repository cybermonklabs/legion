select to_id, count(*)::int from (select r.to_id from refs r
			where r.to_kind = 'ask' and r.to_id = any($1) and r.from_kind = any($2) and not (r.kind = 'mentions' and ((r.from_kind = 'artifact' and exists (
		select 1 from block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.artifact_id::text = r.from_id)) or (r.from_kind = 'comment' and exists (
		select 1 from comment_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.comment_id::text = r.from_id)) or (r.from_kind = 'message' and exists (
		select 1 from message_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.message_id::text = r.from_id)) or (r.from_kind = 'ask' and exists (
		select 1 from ask_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.ask_id::text = r.from_id)))) and not (r.kind = any($4)) and /* visibility predicate: every kind */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = r.from_kind and visible_node.id = case r.from_kind when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = r.from_id) else r.from_id end), true) union all select r.to_id from block_refs r
			where r.to_kind = 'ask' and r.to_id = any($1) and (r.to_types is null or block_ref_listed(r.to_types, r.to_id))
			and r.node_kind is null and not (r.kind = any($4)) and /* visibility predicate: block */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'block' and visible_node.id = r.from_node), true) union all select r.to_id from graph_tuples r
			where r.to_kind = 'ask' and r.to_id = any($1) and r.from_kind = 'block' and r.kind <> 'in_document'
			and r.kind <> 'part_of' and r.asserted and r.seq = (select newest.seq from (select distinct on (t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id) t.seq
			from graph_tuples t
			where t.from_kind = r.from_kind and t.from_id = r.from_id
			and t.kind = r.kind and t.to_kind = r.to_kind
			and t.to_id = r.to_id and t.to_kind <> 'value'
			order by t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.seq desc) newest)
			and (r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_id, r.kind), r.to_id))
			and exists (select 1 from block_refs projected
		where projected.node_kind = 'block' and projected.node_address = r.from_id
			and projected.kind = r.kind and projected.to_kind = r.to_kind
			and projected.to_id = r.to_id) and not (r.kind = any($4)) and exists (select 1 from graph_nodes live
		where live.kind = 'block' and live.id = r.from_id and live.state <> 'gone'
			and /* visibility predicate: block */(live.visibility <> 'author' or coalesce(case
		when coalesce(live.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'owner') else live.made_by->>'owner' end)
		when live.made_by->>'kind' = 'user' and coalesce(live.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'id', '') <> ''
		     and (coalesce(live.made_by->>'kind', '') <> 'session' or coalesce((live.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(live.made_by->>'kind', ''), 'id', case when coalesce(live.made_by->>'kind', '') = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(live.made_by->>'service') else live.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false))) union all select r.to_id from comment_block_refs r join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
			where r.to_kind = 'ask' and r.to_id = any($1) and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: comment_block */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'comment_block' and visible_node.id = r.from_node), true) union all select r.to_id from message_block_refs r join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
			where r.to_kind = 'ask' and r.to_id = any($1) and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: message_block */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message_block' and visible_node.id = r.from_node), true) union all select r.to_id from ask_block_refs r join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
			where r.to_kind = 'ask' and r.to_id = any($1) and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: ask_block */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask_block' and visible_node.id = r.from_node), true) union all select part.ask_id::text from refs r join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and r.from_kind = any($2) and not (r.kind = 'mentions' and ((r.from_kind = 'artifact' and exists (
		select 1 from block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.artifact_id::text = r.from_id)) or (r.from_kind = 'comment' and exists (
		select 1 from comment_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.comment_id::text = r.from_id)) or (r.from_kind = 'message' and exists (
		select 1 from message_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.message_id::text = r.from_id)) or (r.from_kind = 'ask' and exists (
		select 1 from ask_block_refs b where b.to_kind = r.to_kind and b.to_id = r.to_id
		and b.ask_id::text = r.from_id)))) and not (r.kind = any($4)) and /* visibility predicate: every kind */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = r.from_kind and visible_node.id = case r.from_kind when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = r.from_id) else r.from_id end), true) union all select part.ask_id::text from block_refs r join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and (r.to_types is null or block_ref_listed(r.to_types, r.to_id))
			and r.node_kind is null and not (r.kind = any($4)) and /* visibility predicate: block */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'block' and visible_node.id = r.from_node), true) union all select part.ask_id::text from graph_tuples r join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and r.from_kind = 'block' and r.kind <> 'in_document'
			and r.kind <> 'part_of' and r.asserted and r.seq = (select newest.seq from (select distinct on (t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id) t.seq
			from graph_tuples t
			where t.from_kind = r.from_kind and t.from_id = r.from_id
			and t.kind = r.kind and t.to_kind = r.to_kind
			and t.to_id = r.to_id and t.to_kind <> 'value'
			order by t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.seq desc) newest)
			and (r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_id, r.kind), r.to_id))
			and exists (select 1 from block_refs projected
		where projected.node_kind = 'block' and projected.node_address = r.from_id
			and projected.kind = r.kind and projected.to_kind = r.to_kind
			and projected.to_id = r.to_id) and not (r.kind = any($4)) and exists (select 1 from graph_nodes live
		where live.kind = 'block' and live.id = r.from_id and live.state <> 'gone'
			and /* visibility predicate: block */(live.visibility <> 'author' or coalesce(case
		when coalesce(live.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'owner') else live.made_by->>'owner' end)
		when live.made_by->>'kind' = 'user' and coalesce(live.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'id', '') <> ''
		     and (coalesce(live.made_by->>'kind', '') <> 'session' or coalesce((live.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(live.made_by->>'kind', ''), 'id', case when coalesce(live.made_by->>'kind', '') = 'person' then user_threads_login(live.made_by->>'id') else live.made_by->>'id' end)
		when coalesce(live.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(live.made_by->>'service') else live.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false))) union all select part.ask_id::text from comment_block_refs r join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: comment_block */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'comment_block' and visible_node.id = r.from_node), true) union all select part.ask_id::text from message_block_refs r join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: message_block */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message_block' and visible_node.id = r.from_node), true) union all select part.ask_id::text from ask_block_refs r join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id join ask_blocks part on part.node_id = r.to_id
			where r.to_kind = 'ask_block' and part.ask_id::text = any($1) and part.position is not null and b.position is not null and not (r.kind = any($4)) and /* visibility predicate: ask_block */coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb)->>'kind', 'id', case when ($3::jsonb)->>'kind' = 'person' then user_threads_login(($3::jsonb)->>'id') else ($3::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask_block' and visible_node.id = r.from_node), true)) edge (to_id) group by to_id
