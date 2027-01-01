package graph

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const personNodeRelations = `array_remove(array[case when kept.wrote then '` + graphstore.TupleAuthoredBy + `' end, case when kept.received then '` + graphstore.TupleDeliveredTo + `' end], null)`

const personNodeProjects = `placed(project_key) as (
		(select project_key from person_node_hours where login = $1 order by project_key limit 1)
		union all
		select later.project_key from placed cross join lateral (
			select project_key from person_node_hours where login = $1 and project_key > placed.project_key order by project_key limit 1
		) later
	)`

var keptStoredJoin, _ = refs.StoredNodeJoin("kept.kind", "kept.id")

var personNodeKept = `
		select 1 from person_nodes kept
		` + keptStoredJoin + `
		where kept.login = $1 and ` + refs.VisibleNode("kept.kind", "kept.id", "$2") + `
		  and ` + personNodeNotGone

var personPageShownKeptQuery = `
	with recursive ` + personNodeProjects + `
	select exists (
		select 1 from graph_nodes
		where kind = '` + graphstore.KindPerson + `' and id = $1 and state <> '` + graphstore.StateGone + `'
		  and ` + refs.VisibleRow("graph_nodes", "$2") + `
	) and (exists (
		select 1 from placed counted
		cross join lateral (` + personNodeKept + ` and kept.project_key = counted.project_key limit 1) visible
	) or exists (` + personNodeKept + ` and kept.project_key is null
	))`

const (
	personNodesPageEnd = `$3::bigint + least($4::bigint, 9223372036854775807 - $3::bigint)`

	personNodesFirstBin = `timestamptz '2000-01-01 00:00:00+00'`
)

var personNodesKeptQuery = `with recursive ` + personNodeProjects + `, unlike as materialized (
		` + refs.UnlikeComments("$2") + `
	), hidden as materialized (
		select kept.id, kept.project_key, date_bin('1 hour', kept.at, ` + personNodesFirstBin + `) as hour
		from unlike
		join person_nodes kept on kept.kind = '` + graphstore.KindComment + `' and kept.id = unlike.id and kept.login = $1
		where unlike.stored_state = '` + graphstore.StateGone + `' or unlike.seen is false
	), others as materialized (
		select stored.* from (
			select ` + graphstore.AddressKindSQL("n.kind", "n.id") + ` as kind, n.id, ` + personNodeRelations + ` as relations, n.made_at as created_at, n.kind as stored_kind,
			       ` + refs.StoredRowOf("n") + `,
			       case when n.kind <> '` + graphstore.KindInteraction + `' then ` + refs.StandingIssueSQL("n.kind", "n.id", "$6") + ` end as issue_key
			from person_nodes kept
			join graph_nodes n on n.kind = kept.kind and n.id = kept.id
			where kept.login = $1 and kept.project_key is null and kept.listed and kept.kind <> '` + graphstore.KindComment + `' and n.state <> '` + graphstore.StateGone + `'
			  and ` + fmt.Sprintf(core.InAskedProjects, `n.project_key`) + `
			  and ` + refs.VisibleRow("n", "$2") + `
			offset 0
		) stored
		where stored.kind = '` + graphstore.KindInteraction + `' or stored.issue_key is not null
	), projects as materialized (
		select counted.project_key from placed counted
		where ` + fmt.Sprintf(core.InAskedProjects, `counted.project_key`) + `
	), days as materialized (
		select day, sum(entries) over (order by day desc)::bigint as passed
		from (
			select date_bin('24 hours', hour, ` + personNodesFirstBin + `) as day, sum(entries)::bigint as entries
			from (
				select hours.hour, hours.entries from projects
				join person_node_hours hours on hours.login = $1 and hours.project_key = projects.project_key
				union all
				select hidden.hour, -1 from projects join hidden on hidden.project_key = projects.project_key
			) counted
			group by 1
		) summed
	), start_day as materialized (
		select coalesce(max(passed), 0) as passed, coalesce(min(day), 'infinity') as before
		from days where passed + (select count(*) from others) <= $4::bigint
	), cells as materialized (
		select hours.hour, hours.project_key, hours.entries - coalesce(less.entries, 0) as entries
		from projects
		join person_node_hours hours on hours.login = $1 and hours.project_key = projects.project_key and hours.entries > 0
		  and hours.hour < (select before from start_day)
		  and hours.hour >= coalesce((select max(day) from days where passed >= ` + personNodesPageEnd + `), '-infinity')
		left join (select project_key, hour, count(*) as entries from hidden group by 1, 2) less
		  on less.project_key = hours.project_key and less.hour = hours.hour
	), walked as materialized (
		select hour, (select passed from start_day) + sum(sum(entries)) over (order by hour desc) as passed from cells group by hour
	), start as materialized (
		select coalesce(max(passed), (select passed from start_day))::bigint as passed,
		       coalesce(min(hour), (select before from start_day)) as before
		from walked where passed + (select count(*) from others) <= $4::bigint
	), needed as materialized (
		select hour, project_key from cells
		where entries > 0 and hour < (select before from start)
		  and hour >= coalesce((select max(hour) from walked where passed >= ` + personNodesPageEnd + `), '-infinity')
	), listed as (
		select '` + graphstore.KindComment + `'::text as kind, kept.id, ` + personNodeRelations + ` as relations, kept.at as created_at,
		       '` + graphstore.KindComment + `'::text as stored_kind, null::text as stored_state, null::text as stored_visibility, null::text as issue_key
		from (
			select placed.id, placed.at, placed.wrote, placed.received
			from needed
			cross join lateral (
				select kept.id, kept.at, kept.wrote, kept.received from person_nodes kept
				where kept.login = $1 and kept.project_key = needed.project_key
				  and kept.at >= needed.hour and kept.at < needed.hour + interval '1 hour'
				offset 0
			) placed
			where placed.id not in (select id from hidden)
			order by placed.at desc, placed.id desc
			limit ` + personNodesPageEnd + ` - (select passed from start)
		) kept
		union all
		select kind, id, relations, created_at, stored_kind, stored_state, stored_visibility, issue_key from others
	), chosen as (
		select * from listed
		order by created_at desc, kind, id desc
		limit $3 offset $4::bigint - (select passed from start)
	)
	select page.total, page.kind, page.id, page.relations,
	       coalesce(case page.kind
	         when '` + graphstore.KindComment + `' then comment.body
	         when '` + graphstore.KindInteraction + `' then stored.attributes->>'` + graphstore.AttributeWords + `'
	         else ` + refs.StandingTextSQL("stored", "$2") + `
	       end, ''),
	       page.created_at,
	       case
	         when page.kind <> '` + graphstore.KindComment + `' then coalesce('/issues/' || page.issue_key, '')
	         when comment.issue_key is not null then '/issues/' || comment.issue_key || '/comments/' || page.id
	         else '/projects/' || comment.project_key || '/documents/' || comment.slug || '?comment=' || page.id
	       end,
	       page.stored_state, page.stored_visibility, comment.edited_at, comment.deleted_at, comment.deleted_by,
	       ` + refs.ScopeColumnByKind("page.kind", store.CastableUUID("page.id"), "$2") + `
	from (
		select (select count(*) from others) + (select coalesce(max(passed), 0) from days) as total,
		       chosen.kind, chosen.id, chosen.relations, chosen.created_at, chosen.stored_kind,
		       coalesce(chosen.stored_state, unlike.stored_state) as stored_state,
		       coalesce(chosen.stored_visibility, unlike.stored_visibility) as stored_visibility, chosen.issue_key
		from chosen
		left join unlike on chosen.kind = '` + graphstore.KindComment + `' and unlike.id = chosen.id
	) page
	left join lateral (
		select c.body, c.issue_key, c.edited_at, c.deleted_at, c.deleted_by, owner.project_key, owner.slug
		from comments c
		left join artifacts owner on owner.id = c.artifact_id
		where page.kind = '` + graphstore.KindComment + `' and c.id::text = page.id
		limit 1
	) comment on true
	left join lateral (
		select n.kind, n.id, n.attributes from graph_nodes n
		where page.kind <> '` + graphstore.KindComment + `' and n.kind = page.stored_kind and n.id = page.id
		limit 1
	) stored on true
	order by page.created_at desc, page.kind, page.id desc`
