select (select count(*) from (select 'child_of', 'issue', i.key, i.created_at, '', null::uuid from issues i where i.parent_key is not null and i.parent_key = 'NEAR-9001'
		union all
		select 'blocked_by', 'issue', l.issue_key, l.created_at, '', null::uuid from issue_links l where l.kind = 'blocked_by' and l.target_key = 'NEAR-9001'
		union all
		select 'attached_to', 'artifact', a.id::text, a.created_at, a.ref_key, null::uuid from artifacts a where a.issue_key is not null and a.issue_key = 'NEAR-9001'
		union all
		select l.kind, case when l.block_id = '' then l.from_kind when block.ask is not null then 'ask'
				when l.from_kind = 'artifact' then 'block' else l.from_kind || '_block' end, case when l.block_id = '' then l.from_id::text else coalesce(block.ask, block.address) end, l.created_at, case when l.block_id = '' then coalesce(doc.ref_key, '') else '' end, l.from_id from text_links l left join artifacts doc on l.from_kind = 'artifact' and doc.id = l.from_id
			cross join lateral (select
				case when l.block_id <> '' then case l.from_kind when 'artifact' then doc.ref_key else l.from_kind || '/' || l.from_id end || '#' || l.block_id end,
				case when l.from_kind = 'artifact' and l.kind = 'shaped' then (
					select asked.id::text from asks asked where asked.block_artifact_id = l.from_id and block_id_key(asked.block_id) = block_id_key(l.block_id)
						and not (exists (select 1 from (select node.supertag, node.state from (select doc.ref_key || '#' || l.block_id as id offset 0) node_key join graph_nodes node on node.id = node_key.id where node.kind = 'block' offset 0) decision
		where decision.supertag = 'decision' and decision.state <> 'gone')
		or octet_length(doc.ref_key || '#' || l.block_id) > 1024 and exists (select 1 from (select doc.ref_key || '#' || l.block_id as node_id offset 0) decision_key join document_blocks decision on decision.node_id = decision_key.node_id
			where decision.type = 'decision'))) end
			offset 0) block (address, ask) where l.to_kind = 'issue' and l.to_id collate "C" = 'NEAR-9001' and l.kind <> 'mentions' and (l.kind = 'mentions' or block_ref_listed(block_pointer_targets(block.address, l.kind), l.to_id))
		union all
		select r.kind, (case when r.from_kind = 'block' and (r.from_id like 'lens/%') then 'lens_block' else r.from_kind end), (case when r.from_kind = 'artifact' and r.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = r.from_id), r.from_id)
		else r.from_id end), r.at, '', null::uuid from (select distinct on (t.kind, t.from_kind, t.from_id) t.kind, t.from_kind, t.from_id, t.at, t.legacy_source_seq, t.asserted
			from graph_tuples t
			where t.to_kind = 'issue' and t.to_id = 'NEAR-9001' and t.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by', 'part_of', 'authored_by')
				and (t.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by') or (t.from_kind in ('interaction', 'lens', 'risk', 'constraint') or t.from_kind = 'block' and (t.from_id like 'lens/%')))
			order by t.kind, t.from_kind, t.from_id, t.seq desc) r where r.asserted and r.from_kind not in ('message', 'message_block') and exists (select 1 from graph_nodes live where live.kind = r.from_kind and live.id = r.from_id
				and live.state <> 'gone' offset 0)) as e (kind, other_kind, other_id, created_at, ref_key, item)
		where /* visibility predicate: every kind */(((case when e.other_kind = 'block' and (e.other_id like 'lens/%') then 'lens_block' else e.other_kind end) not in ('constraint', 'interaction', 'lens', 'lens_block', 'refs_author_compared_test', 'refs_credential_compared_test', 'risk') or coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then (case when visible_node.kind = 'interaction' and visible_node.attributes->>'source' = 'going_runs' then coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb -> 'author')->>'kind', 'id', case when ('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb -> 'author')->>'id') else ('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb -> 'author')->>'id' end), false) and coalesce('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb @> '{"person_scope":true}'::jsonb, false) else coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb - 'author'::text - 'person_scope'::text), false) end) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb -> 'author')->>'kind', 'id', case when ('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb -> 'author')->>'id') else ('{"kind":"user","id":"nobody","owner":null,"service":null,"author":{"kind":"person","id":"nobody"}}'::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case e.other_kind when 'lens_block' then 'block' else e.other_kind end) and visible_node.id = case e.other_kind when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = e.other_id) else e.other_id end), true)) and not (case when (case when e.other_kind = 'block' and (e.other_id like 'lens/%') then 'lens_block' else e.other_kind end) in ('constraint', 'lens', 'lens_block', 'risk')
		then exists (with recursive stale_walk (kind, id, below) as (
			select (e.other_kind)::text, (e.other_id)::text, null::text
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
		       where stale_row.ref_key = split_part(stale_foot.id, '#', 1)) is distinct from stale_lens.recorded) else false end)) and e.kind = any('{affects,anchored_to,answers,attached_to,attests,authored_by,blocked_by,changed_by_run,child_of,constrained_by,depends_on,followed_by,has_kind,mentions,needs,owned_by,parent,part_of,prevented_by,replies_to,serves,shaped,triggered_by}'::text[]) and case e.other_kind
			when 'artifact' then exists (select 1 from (select (case when e.other_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (e.other_id)::uuid end) as id offset 0) x_key join artifacts x on x.id = x_key.id)
			when 'ask' then exists (select 1 from (select (case when e.other_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (e.other_id)::uuid end) as id offset 0) x_key join asks x on x.id = x_key.id where true and x.issue_key is distinct from 'NEAR-9001')
			when 'ask_block' then exists (select 1 from (select coalesce(e.item, (select b.ask_id from ask_blocks b
			where b.node_id = e.other_id and b.position is not null)) as id offset 0) t_key join asks t on t.id = t_key.id where true and t.issue_key is distinct from 'NEAR-9001' offset 0)
			when 'block' then exists (select 1 from (select e.other_id as node_id offset 0) x_key join document_blocks x on x.node_id = x_key.node_id
			where not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = x.artifact_id and deletion.deleted_at is not null)
			and (select source_document.ref_key from artifacts source_document where source_document.id = x.artifact_id) = split_part(e.other_id, '#', 1))
			when 'comment' then exists (select 1 from (select (case when e.other_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (e.other_id)::uuid end) as id offset 0) x_key join comments x on x.id = x_key.id where true and (x.issue_key is not null or x.artifact_id is not null) and x.issue_key is distinct from 'NEAR-9001')
			when 'comment_block' then exists (select 1 from (select coalesce(e.item, (select b.comment_id from comment_blocks b
			where b.node_id = e.other_id and b.position is not null)) as id offset 0) t_key join comments t on t.id = t_key.id where true and (t.issue_key is not null or t.artifact_id is not null) and t.issue_key is distinct from 'NEAR-9001' offset 0)
			when 'constraint' then exists (select 1 from graph_nodes x where x.kind = 'constraint' and x.id = e.other_id and x.state <> 'gone')
			when 'issue' then exists (select 1 from issues x where x.key = e.other_id)
			when 'lens' then exists (select 1 from graph_nodes x where x.kind = 'lens' and x.id = e.other_id and x.state <> 'gone')
			else false end) + (
		select coalesce(sum(case t.from_kind
				when 'comment' then t.whole + cardinality(t.blocks)
				when 'ask' then t.whole + cardinality(t.blocks)
				else t.whole + (
					select count(*) from artifacts d
					cross join unnest(t.blocks) block (id)
					cross join lateral (select 1 from (select d.ref_key || '#' || block.id as node_id offset 0) x_key join document_blocks x on x.node_id = x_key.node_id offset 0) x
					where d.id = t.from_id and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
				) end), 0)::bigint
		from (
			select l.from_kind, l.from_id, count(*) filter (where l.block_id = '') as whole,
			       coalesce(array_agg(l.block_id) filter (where l.block_id <> ''), '{}') as blocks
			from text_links l where l.to_kind = 'issue' and l.to_id collate "C" = 'NEAR-9001' and l.kind = 'mentions'
			group by l.from_kind, l.from_id offset 0
		) t
		where case t.from_kind
			when 'comment' then exists (select 1 from comments x where x.id = t.from_id and (x.issue_key is not null or x.artifact_id is not null) and x.issue_key is distinct from 'NEAR-9001' offset 0)
			when 'ask' then exists (select 1 from asks x where x.id = t.from_id and x.issue_key is distinct from 'NEAR-9001' offset 0)
			else exists (select 1 from artifacts x where x.id = t.from_id offset 0) end)
