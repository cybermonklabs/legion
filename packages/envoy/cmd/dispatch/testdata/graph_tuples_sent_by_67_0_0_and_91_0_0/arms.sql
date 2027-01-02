with graph_relations_appended as (
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	select from_kind, from_id, kind, to_kind, to_id, at, who, (case when source_event = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else source_event end) as source_event, (case when legacy_source_seq = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else legacy_source_seq end) as legacy_source_seq, asserted
	from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::jsonb[], $8::bigint[], $9::bigint[], $10::boolean[])
		with ordinality as tuple(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted, position)
	order by position
	on conflict do nothing
),
graph_conditional_relations_appended as (
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	select from_kind, from_id, kind, to_kind, to_id, at, who, (case when source_event = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else source_event end) as source_event, (case when legacy_source_seq = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else legacy_source_seq end) as legacy_source_seq, asserted
	from unnest($11::text[], $12::text[], $13::text[], $14::text[], $15::text[], $16::timestamptz[], $17::jsonb[], $18::bigint[], $19::bigint[], $20::boolean[])
		with ordinality as tuple(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted, position)
	where true
	order by position
	on conflict do nothing
),
graph_values_appended as (
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	select from_kind, from_id, kind, to_kind, to_id, at, who, (case when source_event = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else source_event end) as source_event, (case when legacy_source_seq = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else legacy_source_seq end) as legacy_source_seq, asserted
	from unnest($21::text[], $22::text[], $23::text[], $24::text[], $25::text[], $26::timestamptz[], $27::jsonb[], $28::bigint[], $29::bigint[], $30::boolean[])
		with ordinality as tuple(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted, position)
	order by position
	on conflict do nothing
),
graph_claims as (
	select claim.from_kind, claim.from_id, claim.kind, claim.to_kind, claim.to_id, claim.at, claim.who,
	       (case when claim.source_event = -1 then (select pg_catalog.currval(pg_catalog.pg_get_serial_sequence('events', 'id'))) else claim.source_event end) as source_event, claim.position
	from unnest($31::text[], $32::text[], $33::text[], $34::text[], $35::text[], $36::timestamptz[], $37::jsonb[], $38::bigint[])
		with ordinality as claim(from_kind, from_id, kind, to_kind, to_id, at, who, source_event, position)
),
graph_claims_held as (
	select claim.from_kind, claim.from_id, claim.kind, claim.to_kind, claim.to_id, claim.at, claim.who,
	       claim.source_event, claim.position, held.to_kind as held_kind, held.to_id as held_id,
	       held.asserted as held_asserted,
	       bool_or(held.asserted and held.to_kind = claim.to_kind and held.to_id = claim.to_id)
	           over (partition by claim.position) as held_at_far_end,
	       bool_or(claim.source_event <> 0 and held.at > claim.at)
	           over (partition by claim.position) as stated_by_newer,
	       row_number() over (partition by claim.position) as nth
	from graph_claims claim
	left join lateral (
		select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.asserted, t.at
			from graph_tuples t
			where t.from_kind = claim.from_kind and t.from_id = claim.from_id
			and t.kind = claim.kind and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
	) held on true
),
graph_claims_stated (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted, position, step) as (
	select from_kind, from_id, kind, held_kind, held_id, at, who,
	       source_event, null::bigint, false, position, 0
	from graph_claims_held
	where held_asserted and (held_kind, held_id) <> (to_kind, to_id)
	  and not coalesce(stated_by_newer, false)
	union all
	select from_kind, from_id, kind, to_kind, to_id, at, who,
	       source_event, null::bigint, true, position, 1
	from graph_claims_held
	where nth = 1 and to_id <> '' and not coalesce(held_at_far_end, false)
	  and not coalesce(stated_by_newer, false)
),
graph_claims_written as (
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
	select from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted from (
		select stated.*, bool_or(exists (
			select 1 from graph_tuples once
			where once.from_kind = stated.from_kind and once.from_id = stated.from_id
				and once.kind = stated.kind and once.to_kind = stated.to_kind and once.to_id = stated.to_id
				and once.source_event = stated.source_event and once.asserted = stated.asserted
				and (md5(octet_length(once.from_kind)::text || ' ' || octet_length(once.from_id)::text || ' ' || octet_length(once.kind)::text || ' ' || octet_length(once.to_kind)::text || ' ' || once.asserted::text || ' ' || once.from_kind || once.from_id || once.kind || once.to_kind || once.to_id)::uuid) = (md5(octet_length(stated.from_kind)::text || ' ' || octet_length(stated.from_id)::text || ' ' || octet_length(stated.kind)::text || ' ' || octet_length(stated.to_kind)::text || ' ' || stated.asserted::text || ' ' || stated.from_kind || stated.from_id || stated.kind || stated.to_kind || stated.to_id)::uuid)
				and once.to_kind <> 'value' and once.source_event <> 0
			offset 0
		)) over (partition by stated.position) as restated
		from graph_claims_stated stated
	) stated
	where not stated.restated
	order by position, step
	on conflict do nothing
)
select 1