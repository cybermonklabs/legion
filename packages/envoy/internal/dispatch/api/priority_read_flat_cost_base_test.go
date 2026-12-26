//go:build !race

package api

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const walkBaseCommit = "439a6fd9d03c97d1809a873ec3d3eef91039b199"

var (
	walkBasePriorityInFlightStatuses = []string{"in_progress", "testing", "needs_review", "retro"}
	walkBasePriorityBacklogStatuses  = []string{"icebox", "backlog"}
)

const walkBasePriorityFaultRows = 50

const walkBasePriorityClosedWindow = "7 days"

const walkBaseParentDepthCapSQL = "32"

func walkBaseSQLStringList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "'" + value + "'"
	}
	return strings.Join(quoted, ", ")
}

func walkBaseAdvancesTupleRead(columns, narrow string) string {
	return `select distinct on (t.from_id, t.to_id) t.from_id, t.to_id` + columns + `
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances'
			and t.to_kind = 'priority'
			` + narrow + `
		order by t.from_id, t.to_id, t.seq desc`
}

const walkBasePriorityListQuery = `
		select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event
		from priority_nodes
		where kind = 'priority' and state = $1
		order by attributes->>'rank' collate "C", id
	`

var walkBasePriorityMemberWalk = `members_spread as (
		select s.key, s.priority, 0 as depth from members_seed s
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m join member_children c on c.parent_key = m.key
		where m.depth < ` + walkBaseParentDepthCapSQL + `
	)`

var walkBasePriorityMemberTerms = `member_children as materialized (
		select parent_key collate "C" as parent_key, key from issues where parent_key is not null
	), members_seed as (
		select newest.from_id as key, newest.to_id as priority
		from (
			` + walkBaseAdvancesTupleRead(`, t.asserted`, `and t.to_id = any($1::text[])`) + `
		) newest
		where newest.asserted
	), ` + walkBasePriorityMemberWalk + `, members as materialized (
		select distinct key, priority from members_spread
	)`

const walkBasePriorityProjectFilter = `(cardinality($2::text[]) = 0 or i.project_key = any($2::text[]))`

func walkBasePriorityBacklogTerms(stated string) string {
	return `backlog_keys as (
		select distinct s.key
		from ` + stated + `
		where i.closed_at is null
			and i.status in (` + walkBaseSQLStringList(walkBasePriorityBacklogStatuses) + `)
	), backlog_stated as materialized (
		select s.key, s.priority
		from members_seed s
		where s.key in (select key from backlog_keys)
	), backlog_above as (
		select k.key, i.parent_key as above, 1 as depth
		from backlog_keys k join issues i on i.key = k.key
		where i.parent_key is not null
		union all
		select a.key, p.parent_key, a.depth + 1
		from backlog_above a join issues p on p.key = a.above
		where p.parent_key is not null and a.depth < ` + walkBaseParentDepthCapSQL + `
	), backlog_carried as (
		select distinct a.key, up.priority
		from backlog_above a
		join members_seed up on up.key = a.above
	), backlog_origins as (
		select r.key, r.priority
		from backlog_stated r
		left join backlog_carried c on c.key = r.key and c.priority = r.priority
		where c.key is null
	)`
}

const walkBasePriorityFaultRowColumns = `'key', i.key, 'title', i.title, 'project', i.project_key, 'status', i.status,
			'assignee', i.assignee, 'claimed_by', i.claimed_by, 'claimed_at', i.claimed_at, 'changed_at', i.updated_at`

func walkBaseBacklogMoveLateral(issue, gate string) string {
	if gate != "" {
		gate += `
			and `
	}
	return `left join lateral (
			select e.created_at, e.actor
			from events e
			where ` + gate + `e.issue_key = ` + issue + `.key and e.type = 'issue.updated'
				and e.payload->'changed' @> '"status"'::jsonb
				and e.payload->>'status' in (` + walkBaseSQLStringList(walkBasePriorityBacklogStatuses) + `)
			order by e.seq desc
			limit 1
		) moved on true`
}

const walkBaseIssueAdvancesColumns = `coalesce(advances.ids, '{}'), coalesce(advances.revision, 0), coalesce(advances.inherited, '{}')`

var walkBaseIssueAdvancesWalk = `advances_chain as (
		select s.key as start, s.key as issue_key, 0 as depth
		from subjects s
		union all
		select c.start, p.parent_key, c.depth + 1
		from advances_chain c join issues p on p.key = c.issue_key
		where p.parent_key is not null and c.depth < ` + walkBaseParentDepthCapSQL + `
	)`

const walkBaseIssueAdvancesLive = `priority_nodes live on live.kind = 'priority' and live.id = cu.to_id
			and live.state = 'live'`

var walkBaseIssueAdvancesTerms = walkBaseIssueAdvancesWalk + `, advances_current as (
		` + walkBaseAdvancesTupleRead(`, t.seq, t.asserted`, `and t.from_id in (select issue_key from advances_chain)`) + `
	), advances as (
		select c.start as issue_key,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as ids,
		       coalesce(max(cu.seq) filter (where c.depth = 0), 0) as revision,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited
		from advances_chain c
		left join advances_current cu on cu.from_id = c.issue_key
		left join ` + walkBaseIssueAdvancesLive + `
		group by c.start
	)`

const walkBaseIssueAdvancesJoin = `left join advances on advances.issue_key = i.key`

var walkBaseReadQuery = `with recursive ` + walkBasePriorityMemberTerms + `, member_issue as materialized (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at,
		       i.closed_at, i.last_seq, i.last_event_at, i.last_event_at_seq
		from (select distinct key collate "C" as key from members) m
		join issues i on i.key = m.key
		where ` + walkBasePriorityProjectFilter + `
	), member_event as materialized (
		select member_issue.key,
		       case when member_issue.last_event_at_seq = member_issue.last_seq then member_issue.last_event_at
		            else (select last_seq_event.created_at
		                  from events last_seq_event
		                  where last_seq_event.issue_key = member_issue.key and last_seq_event.seq = member_issue.last_seq)
		       end as created_at
		from member_issue
		where member_issue.last_seq > 0
	), unplaced as (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at
		from issues i
		where i.closed_at is null
			and i.status in (` + walkBaseSQLStringList(walkBasePriorityInFlightStatuses) + `)
			and ` + walkBasePriorityProjectFilter + `
			and not exists (select 1 from members m where m.key = i.key)
	), ` + walkBasePriorityBacklogTerms(`members_seed s join member_issue i on i.key = s.key`) + `, in_backlog as (
		select p.key, p.title, p.project_key, p.status, p.assignee, p.claimed_by, p.claimed_at, p.updated_at
		from member_issue p
		where p.key in (select key from backlog_origins)
	), backlog_listed as (
		select p.*, moved.created_at as moved_at, moved.actor as moved_by
		from in_backlog p
		` + walkBaseBacklogMoveLateral("p", "") + `
		order by moved.created_at desc nulls last, p.key collate "C" asc
		limit ` + strconv.Itoa(walkBasePriorityFaultRows) + `
	), subjects as (
		select key from backlog_listed
	), ` + walkBaseIssueAdvancesTerms + `
	select
		(select coalesce(jsonb_agg(jsonb_build_object(
		        'priority', counted.priority, 'status', counted.status, 'open', counted.open,
		        'claimed', counted.claimed, 'asks', counted.asks, 'closed', counted.closed)), '[]'::jsonb)
		 from (
			select m.priority, i.status,
			       count(*) filter (where i.closed_at is null) as open,
			       count(*) filter (where i.closed_at is null and i.claimed_by is not null) as claimed,
			       coalesce(sum(open_asks.total) filter (where i.closed_at is null), 0)::bigint as asks,
			       count(*) filter (where i.closed_at >= now() - interval '` + walkBasePriorityClosedWindow + `') as closed
			from members m
			join member_issue i on i.key = m.key
			left join (
				select a.issue_key, count(*) as total
				from asks a
				where a.state = 'open' and a.issue_key in (select key from member_issue)
				group by a.issue_key
			) open_asks on open_asks.issue_key = i.key
			group by m.priority, i.status
		 ) counted) as counts,
		(select coalesce(jsonb_agg(jsonb_build_object('priority', newest.priority, 'at', newest.newest_at)), '[]'::jsonb)
		 from (
			select m.priority, max(member_event.created_at) as newest_at
			from members m
			join member_event on member_event.key = m.key
			group by m.priority
		 ) newest) as newest_events,
		jsonb_build_object(
			'total', (select count(*) from unplaced),
			'counts', (select coalesce(jsonb_object_agg(counted.project_key, counted.total), '{}'::jsonb)
			           from (select project_key, count(*) as total from unplaced group by project_key) counted),
			'rows', (select coalesce(jsonb_agg(jsonb_build_object(` + walkBasePriorityFaultRowColumns + `)), '[]'::jsonb)
			         from (
			           select * from unplaced
			           order by updated_at desc, key collate "C" asc
			           limit ` + strconv.Itoa(walkBasePriorityFaultRows) + `
			         ) i)) as unplaced,
		jsonb_build_object(
			'total', (select count(*) from in_backlog),
			'counts', (select coalesce(jsonb_object_agg(counted.priority, counted.total), '{}'::jsonb)
			           from (
			             select o.priority, count(*) as total
			             from backlog_origins o
			             group by o.priority
			           ) counted),
			'rows', (select coalesce(jsonb_agg(jsonb_build_object(` + walkBasePriorityFaultRowColumns + `,
			           'advances', jsonb_build_array(` + walkBaseIssueAdvancesColumns + `),
			           'moved_at', i.moved_at, 'moved_by', i.moved_by)), '[]'::jsonb)
			         from backlog_listed i
			         ` + walkBaseIssueAdvancesJoin + `)) as parked`

var walkBaseSummaryQuery = `with recursive ` + walkBasePriorityMemberTerms + `, ` +
	walkBasePriorityBacklogTerms(`members_seed s join issues i on i.key = s.key and `+walkBasePriorityProjectFilter) + `
	select count(*) filter (where member_key.key is null),
	       (select count(distinct key) from backlog_origins)
	from issues i
	left join (select distinct key from members) member_key on member_key.key = i.key
	where i.closed_at is null
		and i.status in (` + walkBaseSQLStringList(walkBasePriorityInFlightStatuses) + `)
		and ` + walkBasePriorityProjectFilter

func walkBaseReadPriorities(ctx context.Context, q store.Queryer, summary bool) error {
	rows, err := q.Query(ctx, walkBasePriorityListQuery, "live")
	if err != nil {
		return fmt.Errorf("read the live priorities: %w", err)
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(nil, &id, nil, nil, nil, nil, nil, nil, nil); err != nil {
			rows.Close()
			return fmt.Errorf("read a live priority: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the live priorities: %w", err)
	}
	statement := walkBaseReadQuery
	if summary {
		statement = walkBaseSummaryQuery
	}
	rows, err = q.Query(ctx, statement, ids, []string{})
	if err != nil {
		return fmt.Errorf("read the work under the priorities: %w", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the work under the priorities: %w", err)
	}
	return nil
}
