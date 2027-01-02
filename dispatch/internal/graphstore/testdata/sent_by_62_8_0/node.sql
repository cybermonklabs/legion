with graph_nodes_written as (
	insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)
	select kind, id, supertag, visibility, state, attributes, made_at, made_by, (case when source_event = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else source_event end),
	       project_key, string_to_array(parties, ' ')
	from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::jsonb[], $7::timestamptz[], $8::jsonb[], $9::bigint[], $10::text[], $11::text[]) as node(kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)
	order by kind, id
	on conflict (kind, id) do nothing
	returning kind, id, visibility, state, project_key, parties, made_at, made_by, source_event
),
graph_node_attributes as (
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	select written.kind, written.id, attribute.kind, 'value', attribute.value,
	       written.made_at, written.made_by, written.source_event, null, true
	from graph_nodes_written written
	cross join lateral (values
		('visibility', written.visibility), ('state', written.state),
		('project', written.project_key), ('parties', array_to_string(written.parties, ' ')))
		as attribute(kind, value)
	where attribute.value is not null
	order by written.kind, written.id, attribute.kind
	on conflict (from_kind, from_id, kind, md5(to_id), source_event, asserted)
		where to_kind = 'value' and source_event <> 0
	do nothing
)
select 1
