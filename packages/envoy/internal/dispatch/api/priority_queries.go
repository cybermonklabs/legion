package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	priorityInFlightStatuses = model.IssueStatusesInFlight
	priorityBacklogStatuses  = model.IssueStatusesParked
)

const priorityFaultRows = 50

const priorityClosedWindow = "7 days"

const priorityNoneWritten = "No priority is live now, so the list is empty. Write one, then say which work advances it."

const (
	priorityMemberChildrenTerm = "member_children"
	priorityMemberChildrenCTE  = "CTE " + priorityMemberChildrenTerm
)

// passes (refuseParentTooDeep), so a descendant the cap cuts off is one no chain could have
var priorityMemberTerms = priorityMemberChildrenTerm + ` as materialized (
		select parent_key collate "C" as parent_key, key from issues where parent_key is not null
	), members_seed as (
		select newest.from_id as key, newest.to_id as priority
		from (
			` + prioritystore.AdvancesTupleRead(`, t.asserted`, `and t.to_id = any($1::text[])`) + `
		) newest
		where newest.asserted
	), ` + priorityMemberWalk + `, members as materialized (
		select distinct key, priority from members_spread
	)`

var priorityMemberWalk = prioritystore.AdvancesMemberWalk(priorityMemberChildrenTerm, parentDepthCap)

var priorityStoredMemberTerms = `members as materialized (
		select m.issue_key as key, m.priority_id as priority, m.own
		from priority_members m
		where m.priority_id = any($1::text[])
	), members_seed as (
		select key, priority from members where own
	)`

var priorityViewerMemberTerms = `members as materialized (
		select issue_key as key, priority_id as priority, own
		from public.dispatch_priority_members_for_viewer($1::text[])
	), members_seed as (
		select key, priority from members where own
	)`

var priorityProjectFilter = priorityProjectFilterOn("i")

func priorityProjectFilterOn(issue string) string {
	return `(cardinality($2::text[]) = 0 or ` + issue + `.project_key = any($2::text[]))`
}

func priorityBacklogTerms(stated string) string {
	return `backlog_keys as (
		select distinct s.key
		from ` + stated + `
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(priorityBacklogStatuses) + `)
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
		where p.parent_key is not null and a.depth < ` + parentDepthCapSQL + `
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

const priorityFaultRowColumns = `'key', i.key, 'title', i.title, 'project', i.project_key, 'status', i.status,
			'assignee', i.assignee, 'claimed_by', i.claimed_by, 'claimed_at', i.claimed_at, 'changed_at', i.updated_at`

const (
	priorityMemberIssueTerm = "member_issue"
	priorityNewestEventTerm = "member_event"
	priorityBacklogListTerm = "backlog_listed"

	priorityMemberIssueCTE = "CTE " + priorityMemberIssueTerm
	priorityNewestEventCTE = "CTE " + priorityNewestEventTerm
	priorityBacklogListCTE = "CTE " + priorityBacklogListTerm
)

var priorityReadIssuesQuery = `with recursive ` + priorityStoredMemberTerms + `, ` + priorityMemberIssueTerm + ` as materialized (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at,
		       i.closed_at, i.last_seq, i.last_event_at, i.last_event_at_seq, m.key is not null as member
		from issues i
		left join (select distinct key collate "C" as key from members) m on m.key = i.key
		where ` + priorityProjectFilter + `
			and (m.key is not null or (i.closed_at is null and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)))
	), ` + priorityNewestEventTerms(`member_issue.member and `) + `, unplaced as (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at
		from member_issue i
		where not i.member
	), ` + priorityReadParts

var priorityStoredFieldTerms = `members as materialized (
		select m.issue_key as key, m.priority_id as priority, m.own, m.inherited,
		       m.status, m.closed_at, m.claimed, m.last_seq, m.last_event_at, m.last_event_at_seq, m.project_key
		from priority_members m
		where m.priority_id = any($1::text[])
			and ` + priorityProjectFilterOn("m") + `
	)`

var priorityStoredOriginTerms = `backlog_origins as (
		select m.key, m.priority
		from members m
		where m.own and not m.inherited
			and m.closed_at is null
			and m.status in (` + store.QuoteLiterals(priorityBacklogStatuses) + `)
	)`

var priorityReadQuery, priorityReadReaderQuery = priorityReadQueryOf(issueAdvancesTerms),
	priorityReadQueryOf(issueInheritedValuesTerm("backlog_values", `select key from subjects`) + `, ` + issueAdvancesValuesTerm("backlog_values", false))

func priorityReadQueryOf(advances string) string {
	return `with recursive ` + priorityStoredFieldTerms + `, ` + priorityNewestEventTerm + ` as materialized (
		select probed.key, probed.last_seq,
		       (select last_seq_event.created_at
		        from events last_seq_event
		        where last_seq_event.issue_key = probed.key and last_seq_event.seq = probed.last_seq) as created_at
		from (
			select distinct m.key, m.last_seq
			from members m
			where m.last_seq > 0 and m.last_event_at_seq is distinct from m.last_seq
		) probed
	), unplaced as (
		select i.key, i.project_key, i.updated_at` + priorityUnplacedFrom + `
	), member_counts as materialized (
		select m.priority, m.status, m.project_key as project,
		       count(*) filter (where m.closed_at is null) as open,
		       count(*) filter (where m.closed_at is null and m.claimed) as claimed,
		       coalesce(sum(open_asks.total) filter (where m.closed_at is null), 0)::bigint as asks,
		       count(*) filter (where m.closed_at >= now() - interval '` + priorityClosedWindow + `') as closed,
		       max(case when m.last_event_at_seq = m.last_seq then m.last_event_at
		                else ` + priorityNewestEventTerm + `.created_at
		           end) filter (where m.last_seq > 0) as newest_at,
		       bool_or(m.last_seq > 0) as evented
		from members m
		left join ` + priorityNewestEventTerm + ` on ` + priorityNewestEventTerm + `.key = m.key
			and ` + priorityNewestEventTerm + `.last_seq = m.last_seq
		left join (
			select a.issue_key, count(*) as total
			from asks a
			where a.state = 'open'
			group by a.issue_key
		) open_asks on open_asks.issue_key = m.key
		group by m.priority, m.status, m.project_key
	), ` + priorityStoredOriginTerms + `, in_backlog as (
		select distinct o.key from backlog_origins o
	), ` + priorityBacklogListTerm + ` as (
		select p.key, moved.created_at as moved_at, moved.actor as moved_by
		from in_backlog p
		` + backlogMoveLateral("p", "") + `
		order by moved.created_at desc nulls last, p.key collate "C" asc
		limit ` + strconv.Itoa(priorityFaultRows) + `
	), subjects as (
		select key from backlog_listed
	), ` + advances + priorityReadSelect(
		`member_counts counted`,
		`
			select counted.priority, max(counted.newest_at) as newest_at
			from member_counts counted
			where counted.evented
			group by counted.priority`,
		`(
			           select listed.key from unplaced listed
			           order by listed.updated_at desc, listed.key collate "C" asc
			           limit `+strconv.Itoa(priorityFaultRows)+`
			         ) listed
			         join issues i on i.key = listed.key`,
		`listed`,
		`backlog_listed listed
			         join issues i on i.key = listed.key`,
		`select distinct m.project_key as project from members m join in_backlog b on b.key = m.key`)
}

var priorityReadWalkQuery = `with recursive ` + priorityMemberTerms + `, ` + priorityWalkReads + priorityReadParts

// priorityReadReaderWalkQuery is priorityReadWalkQuery for a reader who may not see every issue:
// the membership passes through the issues that reader cannot see.
var priorityReadReaderWalkQuery = `with recursive ` + priorityReaderMemberTerms + `, ` + priorityWalkReads +
	priorityReadPartsOf(priorityReaderOriginTerms, issueAdvancesValuesTerm(priorityMemberValuesTerm, false))

const priorityMemberValuesTerm = "member_values"

var priorityReaderMemberTerms = issueInheritedValuesTerm(priorityMemberValuesTerm, `select i.key from issues i where `+priorityProjectFilter) + `, members as materialized (
		select distinct v.issue_key as key, held.priority
		from ` + priorityMemberValuesTerm + ` v cross join unnest(v.ids || v.inherited) as held(priority)
		where held.priority = any($1::text[])
	)`

var priorityReaderOriginTerms = `backlog_origins as (
		select i.key, stated.priority
		from ` + priorityMemberValuesTerm + ` v
		join issues i on i.key = v.issue_key
		cross join unnest(v.origins) as stated(priority)
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(priorityBacklogStatuses) + `)
			and stated.priority = any($1::text[])
	)`

var priorityWalkReads = priorityMemberIssueTerm + ` as materialized (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at,
		       i.closed_at, i.last_seq, i.last_event_at, i.last_event_at_seq
		from (select distinct key collate "C" as key from members) m
		join issues i on i.key = m.key
		where ` + priorityProjectFilter + `
	), ` + priorityNewestEventTerms(``) + `, unplaced as (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at` + priorityUnplacedFrom + `
	), `

var priorityUnplacedFrom = `
		from issues i
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
			and ` + priorityProjectFilter + `
			and not exists (select 1 from members m where m.key = i.key)`

func priorityNewestEventTerms(member string) string {
	return priorityNewestEventTerm + ` as materialized (
		select member_issue.key,
		       case when member_issue.last_event_at_seq = member_issue.last_seq then member_issue.last_event_at
		            else (select last_seq_event.created_at
		                  from events last_seq_event
		                  where last_seq_event.issue_key = member_issue.key and last_seq_event.seq = member_issue.last_seq)
		       end as created_at
		from member_issue
		where ` + member + `member_issue.last_seq > 0
	)`
}

var priorityReadParts = priorityReadPartsOf(priorityBacklogTerms(`members_seed s join member_issue i on i.key = s.key`), issueAdvancesTerms)

func priorityReadPartsOf(origins, advances string) string {
	return origins + `, in_backlog as (
		select p.key, p.title, p.project_key, p.status, p.assignee, p.claimed_by, p.claimed_at, p.updated_at
		from member_issue p
		where p.key in (select key from backlog_origins)
	), ` + priorityBacklogListTerm + ` as (
		select p.*, moved.created_at as moved_at, moved.actor as moved_by
		from in_backlog p
		` + backlogMoveLateral("p", "") + `
		order by moved.created_at desc nulls last, p.key collate "C" asc
		limit ` + strconv.Itoa(priorityFaultRows) + `
	), subjects as (
		select key from backlog_listed
	), ` + advances + priorityReadSelect(
		`(
			select m.priority, i.status, i.project_key as project,
			       count(*) filter (where i.closed_at is null) as open,
			       count(*) filter (where i.closed_at is null and i.claimed_by is not null) as claimed,
			       coalesce(sum(open_asks.total) filter (where i.closed_at is null), 0)::bigint as asks,
			       count(*) filter (where i.closed_at >= now() - interval '`+priorityClosedWindow+`') as closed
			from members m
			join member_issue i on i.key = m.key
			left join (
				select a.issue_key, count(*) as total
				from asks a
				where a.state = 'open' and a.issue_key in (select key from member_issue)
				group by a.issue_key
			) open_asks on open_asks.issue_key = i.key
			group by m.priority, i.status, i.project_key
		 ) counted`,
		`
			select m.priority, max(member_event.created_at) as newest_at
			from members m
			join member_event on member_event.key = m.key
			group by m.priority`,
		`(
			           select * from unplaced
			           order by updated_at desc, key collate "C" asc
			           limit `+strconv.Itoa(priorityFaultRows)+`
			         ) i`,
		`i`,
		`backlog_listed i`,
		`select distinct project_key as project from in_backlog`)
}

func priorityReadSelect(counts, newest, unplaced, moved, parked, parkedProjects string) string {
	return `
	select
		(select coalesce(jsonb_agg(jsonb_build_object(
		        'priority', counted.priority, 'status', counted.status, 'open', counted.open,
		        'claimed', counted.claimed, 'asks', counted.asks, 'closed', counted.closed, 'project', counted.project)), '[]'::jsonb)
		 from ` + counts + `) as counts,
		(select coalesce(jsonb_agg(jsonb_build_object('priority', newest.priority, 'at', newest.newest_at)), '[]'::jsonb)
		 from (` + newest + `
		 ) newest) as newest_events,
		jsonb_build_object(
			'total', (select count(*) from unplaced),
			'counts', (select coalesce(jsonb_object_agg(counted.project_key, counted.total), '{}'::jsonb)
			           from (select project_key, count(*) as total from unplaced group by project_key) counted),
			'rows', (select coalesce(jsonb_agg(jsonb_build_object(` + priorityFaultRowColumns + `)), '[]'::jsonb)
			         from ` + unplaced + `)) as unplaced,
		jsonb_build_object(
			'total', (select count(*) from in_backlog),
			'projects', (select coalesce(jsonb_agg(source.project), '[]'::jsonb) from (` + parkedProjects + `) source),
			'counts', (select coalesce(jsonb_object_agg(counted.priority, counted.total), '{}'::jsonb)
			           from (
			             select o.priority, count(*) as total
			             from backlog_origins o
			             group by o.priority
			           ) counted),
			'rows', (select coalesce(jsonb_agg(jsonb_build_object(` + priorityFaultRowColumns + `,
			           'advances', jsonb_build_array(` + issueAdvancesColumns + `),
			           'moved_at', ` + moved + `.moved_at, 'moved_by', ` + moved + `.moved_by)), '[]'::jsonb)
			         from ` + parked + `
			         ` + issueAdvancesJoin + `)) as parked`
}

var prioritySummaryWalkQuery = `with recursive ` + priorityMemberTerms + `, ` +
	priorityBacklogTerms(`members_seed s join issues i on i.key = s.key and `+priorityProjectFilter) + prioritySummaryCounts

<<<<<<< 05a4f6ee
var (
	priorityReadViewerQuery    = strings.Replace(priorityReadWalkQuery, priorityMemberTerms, priorityViewerMemberTerms, 1)
	prioritySummaryViewerQuery = strings.Replace(prioritySummaryWalkQuery, priorityMemberTerms, priorityViewerMemberTerms, 1)
)

||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
var prioritySummaryReaderWalkQuery = `with recursive ` + priorityReaderMemberTerms + `, ` + priorityReaderOriginTerms + prioritySummaryCounts

>>>>>>> origin/legion/i19-e812
var prioritySummaryCounts = `
	select count(*) filter (where member_key.key is null),
	       (select count(distinct key) from backlog_origins),
	       coalesce(array_agg(distinct i.project_key) filter (where member_key.key is null), '{}'::text[]),
	       array(select distinct parked.project_key from issues parked where parked.key in (select key from backlog_origins))
	from issues i
	left join (select distinct key from members) member_key on member_key.key = i.key
	where i.closed_at is null
		and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
		and ` + priorityProjectFilter

var prioritySummaryIssuesQuery = `with recursive ` + priorityStoredMemberTerms + `, open_issue as materialized (
		select i.key, i.status, i.closed_at, i.project_key
		from issues i
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(slices.Concat(priorityInFlightStatuses, priorityBacklogStatuses)) + `)
			and ` + priorityProjectFilter + `
	), ` + priorityBacklogTerms(`members_seed s join open_issue i on i.key = s.key`) + `
	select count(*) filter (where member_key.key is null),
	       (select count(distinct key) from backlog_origins),
	       coalesce(array_agg(distinct i.project_key) filter (where member_key.key is null), '{}'::text[]),
	       array(select distinct parked.project_key from open_issue parked where parked.key in (select key from backlog_origins))
	from open_issue i
	left join (select distinct key from members) member_key on member_key.key = i.key
	where i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)`

var prioritySummaryQuery = `with recursive ` + priorityStoredFieldTerms + `, ` + priorityStoredOriginTerms + prioritySummaryCounts

func backlogMoveLateral(issue, gate string) string {
	if gate != "" {
		gate += `
			and `
	}
	return `left join lateral (
			select e.created_at, e.actor
			from events e
			where ` + gate + `e.issue_key = ` + issue + `.key and e.type = 'issue.updated'
				and e.payload->'changed' @> '"status"'::jsonb
				and e.payload->>'status' in (` + store.QuoteLiterals(priorityBacklogStatuses) + `)
			order by e.seq desc
			limit 1
		) moved on true`
}

func (s *server) priorityMembersFilled(ctx context.Context) bool {
	return s.priorityMembers.done(ctx, s.clock(), s.deps.Store.PriorityMembersFillDone,
		"dispatch: read whether the priority_members fill is finished; the priorities read walks the issues until a read answers")
}

func (s *server) priorityMembersFieldsFilled(ctx context.Context) bool {
	return s.priorityMembersFields.done(ctx, s.clock(), s.deps.Store.PriorityMembersFieldsFillDone,
		"dispatch: read whether the priority_members fields fill is finished; the priorities read takes the fields from issues until a read answers")
}

func (s *server) priorityMembersOrderFilled(ctx context.Context) bool {
	return s.priorityMembersOrder.done(ctx, s.clock(), s.deps.Store.PriorityMembersOrderFillDone,
		"dispatch: read whether the priority_members order fill is finished; a priority's page sends the listing's text until a read answers")
}

func (s *server) readPriorities(ctx context.Context, projects []string, summary bool) (displaymodel.Priorities, int, error) {
	read, summarize := priorityReadQuery, prioritySummaryQuery
	membersFilled := s.priorityMembersFilled(ctx)
	fieldsFilled := membersFilled && s.priorityMembersFieldsFilled(ctx)
	switch hides := viewerHidesRows(ctx); {
	case hides && fieldsFilled:
		read = priorityReadReaderQuery
	case hides:
		read, summarize = priorityReadReaderWalkQuery, prioritySummaryReaderWalkQuery
	case !membersFilled:
		read, summarize = priorityReadWalkQuery, prioritySummaryWalkQuery
<<<<<<< 05a4f6ee
		if _, atCut := asof.CutFrom(ctx); !atCut && viewerHidesRows(ctx) {
			read, summarize = priorityReadViewerQuery, prioritySummaryViewerQuery
		}
	case !s.priorityMembersFieldsFilled(ctx):
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	case !s.priorityMembersFieldsFilled(ctx):
=======
	case !fieldsFilled:
>>>>>>> origin/legion/i19-e812
		read, summarize = priorityReadIssuesQuery, prioritySummaryIssuesQuery
	case viewerHidesRows(ctx):
		read, summarize = priorityReadIssuesQuery, prioritySummaryIssuesQuery
	}
	nodes, err := prioritystore.List(ctx, s.deps.Store.Pool)
	if err != nil {
		return displaymodel.Priorities{}, 0, err
	}
	for _, node := range nodes {
		collectContentProtection(ctx, displaymodel.SearchProtection{
			Project: node.Project, Owner: node.Owner, Parties: node.Parties,
		})
	}
	body := displaymodel.Priorities{
		Priorities:          make([]displaymodel.PriorityRow, 0, len(nodes)),
		WorkUnderNoPriority: model.WorkUnderNoPriority{ByProject: map[string]int{}, Issues: []model.PriorityIssue{}},
		PriorityWorkParked:  model.PriorityWorkParked{ByPriority: map[string]int{}, Issues: []model.PriorityIssue{}},
	}
	if len(nodes) == 0 {
		body.Empty = priorityNoneWritten
	}
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		ids = append(ids, node.ID)
	}

	if summary {
		var unplacedProjects, parkedProjects []string
		if err := s.deps.Store.Pool.QueryRow(ctx, summarize, ids, projects).
			Scan(&body.WorkUnderNoPriority.Count, &body.PriorityWorkParked.Count, &unplacedProjects, &parkedProjects); err != nil {
			return displaymodel.Priorities{}, 0, fmt.Errorf("count the work under no priority and the work in backlog or icebox: %w", err)
		}
		for _, project := range unplacedProjects {
			collectContentProtection(ctx, displaymodel.SearchProtection{Project: &project})
		}
		for _, project := range parkedProjects {
			collectContentProtection(ctx, displaymodel.SearchProtection{Project: &project})
		}
		return body, len(nodes), nil
	}
	var answer priorityReadAnswer
	read = issueAdvancesReadQuery(ctx, read)
	if err := s.deps.Store.Pool.SendBatch(ctx, priorityReadBatch(read, ids, projects, &answer)).Close(); err != nil {
		return displaymodel.Priorities{}, 0, fmt.Errorf("read the work under the priorities: %w", err)
	}
	for _, counted := range answer.counts {
		collectContentProtection(ctx, displaymodel.SearchProtection{Project: &counted.Project})
	}
	for project := range answer.unplaced.Counts {
		collectContentProtection(ctx, displaymodel.SearchProtection{Project: &project})
	}
	for _, project := range answer.parked.Projects {
		collectContentProtection(ctx, displaymodel.SearchProtection{Project: &project})
	}
	at := make(map[string]int, len(nodes))
	for _, node := range nodes {
		at[node.ID] = len(body.Priorities)
		body.Priorities = append(body.Priorities, displaymodel.PriorityRow{
			Priority: priorityFrom(node),
			Work:     model.PriorityWork{ByStatus: zeroPriorityStatusCounts()},
		})
	}
	answer.fill(&body, at)
	return body, len(nodes), nil
}

const priorityReadStatementTimeout = 70 * time.Second

func priorityReadBatch(read string, ids, projects []string, answer *priorityReadAnswer) *pgx.Batch {
	batch := &pgx.Batch{}
	store.QueueBoundedRead(batch, priorityReadStatementTimeout)
	batch.Queue(read, ids, projects).QueryRow(func(row pgx.Row) error {
		return row.Scan(answer.targets()...)
	})
	return batch
}

func zeroPriorityStatusCounts() map[string]int {
	counts := make(map[string]int, len(model.IssueStatuses))
	for _, status := range model.IssueStatuses {
		counts[status] = 0
	}
	return counts
}

type priorityReadAnswer struct {
	counts   []priorityStatusCount
	newest   []priorityNewestEvent
	unplaced priorityFault
	parked   priorityFault
}

func (a *priorityReadAnswer) targets() []any {
	return []any{&a.counts, &a.newest, &a.unplaced, &a.parked}
}

type priorityStatusCount struct {
	Priority string `json:"priority"`
	Project  string `json:"project"`
	Status   string `json:"status"`
	Open     int    `json:"open"`
	Claimed  int    `json:"claimed"`
	Asks     int    `json:"asks"`
	Closed   int    `json:"closed"`
}

type priorityNewestEvent struct {
	Priority string     `json:"priority"`
	At       *time.Time `json:"at"`
}

func (a priorityReadAnswer) fill(body *displaymodel.Priorities, at map[string]int) {
	for _, counted := range a.counts {
		index, listed := at[counted.Priority]
		if !listed {
			continue
		}
		row := &body.Priorities[index]
		row.Work.ByStatus[counted.Status] += counted.Open
		row.Work.Claimed += counted.Claimed
		row.Work.OpenAsks += counted.Asks
		row.Work.ClosedLast7Days += counted.Closed
	}
	for _, newest := range a.newest {
		if index, listed := at[newest.Priority]; listed {
			body.Priorities[index].Work.NewestEventAt = inUTC(newest.At)
		}
	}
	count, counts, issues := a.unplaced.resolve(false)
	body.WorkUnderNoPriority = model.WorkUnderNoPriority{Count: count, ByProject: counts, Issues: issues}
	count, counts, issues = a.parked.resolve(true)
	body.PriorityWorkParked = model.PriorityWorkParked{Count: count, ByPriority: counts, Issues: issues}
}

func inUTC(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}

type priorityFault struct {
	Total    int                `json:"total"`
	Projects []string           `json:"projects"`
	Counts   map[string]int     `json:"counts"`
	Rows     []priorityFaultRow `json:"rows"`
}

type priorityFaultRow struct {
	Key       string                `json:"key"`
	Title     string                `json:"title"`
	Project   string                `json:"project"`
	Status    string                `json:"status"`
	Assignee  *string               `json:"assignee"`
	ClaimedBy *model.Actor          `json:"claimed_by"`
	ClaimedAt *time.Time            `json:"claimed_at"`
	ChangedAt time.Time             `json:"changed_at"`
	Advances  priorityFaultAdvances `json:"advances"`
	MovedAt   *time.Time            `json:"moved_at"`
	MovedBy   *model.Actor          `json:"moved_by"`
}

type priorityFaultAdvances advancesScan

func (a *priorityFaultAdvances) UnmarshalJSON(raw []byte) error {
	var columns []json.RawMessage
	if err := json.Unmarshal(raw, &columns); err != nil {
		return err
	}
	targets := (*advancesScan)(a).targets()
	if len(columns) != len(targets) {
		return fmt.Errorf("the advances of a row in backlog or icebox hold %d values, want %d", len(columns), len(targets))
	}
	for index, target := range targets {
		if err := json.Unmarshal(columns[index], target); err != nil {
			return err
		}
	}
	return nil
}

func (r priorityFaultRow) resolve() model.PriorityIssue {
	issue := model.PriorityIssue{
		Key:       r.Key,
		Title:     r.Title,
		Project:   r.Project,
		Status:    r.Status,
		Assignee:  r.Assignee,
		ChangedAt: r.ChangedAt.UTC(),
		Advances:  (*advancesScan)(&r.Advances).resolve(),
		MovedAt:   inUTC(r.MovedAt),
		MovedBy:   r.MovedBy,
	}
	if r.ClaimedBy != nil && r.ClaimedAt != nil {
		issue.Claim = &model.IssueClaim{Actor: *r.ClaimedBy, At: r.ClaimedAt.UTC()}
	}
	return issue
}

func (f priorityFault) resolve(parked bool) (int, map[string]int, []model.PriorityIssue) {
	issues := make([]model.PriorityIssue, 0, len(f.Rows))
	for _, row := range f.Rows {
		issues = append(issues, row.resolve())
	}
	slices.SortFunc(issues, func(a, b model.PriorityIssue) int {
		if parked {
			if order := comparePriorityTimes(a.MovedAt, b.MovedAt); order != 0 {
				return order
			}
		} else if order := b.ChangedAt.Compare(a.ChangedAt); order != 0 {
			return order
		}
		return strings.Compare(a.Key, b.Key)
	})
	return f.Total, f.Counts, issues
}

func comparePriorityTimes(a, b *time.Time) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	default:
		return b.Compare(*a)
	}
}
