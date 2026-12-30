
		select t.to_id, n.id,
			n.attributes || coalesce(jsonb_build_object('tasks', v.to_id::jsonb), '{}'::jsonb)
				|| coalesce(jsonb_build_object('version', w.to_id::bigint), '{}'::jsonb),
			coalesce(v.at, n.made_at), (select count(*)
		from workflow_tuples part, lateral (select 1 from workflow_tuples v
			where v.from_kind = part.from_kind and v.from_id = part.from_id and v.to_kind = 'value'
			union all
			select 1 from workflow_tuples r
			where r.from_kind = part.from_kind and r.from_id = part.from_id and r.to_kind <> 'value') tuples
		where part.to_kind = 'issue' and part.to_id = t.to_id and part.kind = 'part_of'
			and part.from_kind = 'plan' and part.asserted)
		from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id and v.kind = 'tasks'
			and v.to_kind = 'value' and v.asserted
		left join workflow_tuples w on w.from_kind = n.kind and w.from_id = n.id and w.kind = 'version'
			and w.to_kind = 'value' and w.asserted and w.at = v.at
		where t.to_kind = 'issue' and t.to_id = any($1) and t.kind = 'part_of'
			and t.from_kind = 'plan' and t.asserted
	