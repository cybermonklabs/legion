with rest (kind, from_kind, from_id, created_at, ref_key, item) as materialized (
			select 'child_of', 'issue', i.key, i.created_at, '', null::uuid from issues i where i.parent_key is not null and i.parent_key = 'NEAR-9001'
			union all
			select 'blocked_by', 'issue', l.issue_key, l.created_at, '', null::uuid from issue_links l where l.kind = 'blocked_by' and l.target_key = 'NEAR-9001'
			union all
			select 'attached_to', 'artifact', a.id::text, a.created_at, a.ref_key, null::uuid from artifacts a where a.issue_key is not null and a.issue_key = 'NEAR-9001'
			union all
			select r.kind, (case when r.from_kind = 'block' and (r.from_id like 'lens/%') then 'lens_block' else r.from_kind end), (case when r.from_kind = 'artifact' and r.kind = 'changed_by_run'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = r.from_id), r.from_id)
		else r.from_id end), r.at, '', null::uuid from (select distinct on (t.kind, t.from_kind, t.from_id) t.kind, t.from_kind, t.from_id, t.at, t.legacy_source_seq, t.asserted
			from graph_tuples t
			where t.to_kind = 'issue' and t.to_id = 'NEAR-9001' and t.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by', 'part_of', 'authored_by')
				and (t.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by') or (t.from_kind in ('interaction', 'lens', 'risk', 'constraint') or t.from_kind = 'block' and (t.from_id like 'lens/%')))
			order by t.kind, t.from_kind, t.from_id, t.seq desc) r where r.asserted and r.from_kind not in ('message', 'message_block')
		),
		texts as materialized (
			select l.from_kind, l.from_id, max(l.created_at) as at, bool_or(l.kind = 'shaped') as shapes
			from text_links l where l.to_kind = 'issue' and l.to_id collate "C" = 'NEAR-9001' group by l.from_kind, l.from_id
		),
		newest as materialized (
			select t.from_kind, t.from_id, t.at from (select * from texts t order by t.at desc offset 0) t
			where case t.from_kind
			when 'comment' then exists (select 1 from comments x where x.id = t.from_id and (x.issue_key is not null or x.artifact_id is not null) and x.issue_key is distinct from 'NEAR-9001' offset 0)
			when 'ask' then exists (select 1 from asks x where x.id = t.from_id and x.issue_key is distinct from 'NEAR-9001' offset 0)
			else exists (select 1 from artifacts x where x.id = t.from_id offset 0) end limit 53
		),
		taken (from_kind, from_id) as (
			select n.from_kind, n.from_id from newest n
			union select t.from_kind, t.from_id from texts t where t.shapes or t.from_kind = 'ask'
			union select 'artifact', (case when pg_input_is_valid(r.from_id, 'uuid') then (r.from_id)::uuid end) from rest r where r.from_kind = 'artifact'
		)
		select kind, from_kind, from_id, ref_key, coalesce(item::text, ''),
		       created_at > coalesce((select min(n.at) from newest n having count(*) = 53), '-infinity')
		from (select * from rest union all select l.kind, case when l.block_id = '' then l.from_kind when block.ask is not null then 'ask'
				when l.from_kind = 'artifact' then 'block' else l.from_kind || '_block' end, case when l.block_id = '' then l.from_id::text else coalesce(block.ask, block.address) end, l.created_at, case when l.block_id = '' then coalesce(doc.ref_key, '') else '' end, l.from_id from (select link.* from taken t cross join lateral (
				select * from text_links l where l.from_kind = t.from_kind and l.from_id = t.from_id and l.to_kind = 'issue' and l.to_id collate "C" = 'NEAR-9001' offset 0
			) link) l left join artifacts doc on l.from_kind = 'artifact' and doc.id = l.from_id
			cross join lateral (select
				case when l.block_id <> '' then case l.from_kind when 'artifact' then doc.ref_key else l.from_kind || '/' || l.from_id end || '#' || l.block_id end,
				case when l.from_kind = 'artifact' and l.kind = 'shaped' then (
					select asked.id::text from asks asked where asked.block_artifact_id = l.from_id and block_id_key(asked.block_id) = block_id_key(l.block_id)
						and not (exists (select 1 from (select node.supertag, node.state from (select doc.ref_key || '#' || l.block_id as id offset 0) node_key join graph_nodes node on node.id = node_key.id where node.kind = 'block' offset 0) decision
		where decision.supertag = 'decision' and decision.state <> 'gone')
		or octet_length(doc.ref_key || '#' || l.block_id) > 1024 and exists (select 1 from (select doc.ref_key || '#' || l.block_id as node_id offset 0) decision_key join document_blocks decision on decision.node_id = decision_key.node_id
			where decision.type = 'decision'))) end
			offset 0) block (address, ask) where true) as c (kind, from_kind, from_id, created_at, ref_key, item)
		order by created_at desc, kind, from_kind, from_id
