package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	priorityInFlightStatuses = model.IssueStatusesInFlight
)

const priorityFaultRows = 50

const priorityClosedWindow = "7 days"

const priorityNoneWritten = "No priority is live now, so the list is empty. Write one, then say which work advances it."

var priorityProjectFilter = priorityProjectFilterOn("i")

// noPriorityProject is the key of no project. A caller who sees none of the projects asked for is
// read with it, since the filter takes an empty list as every project.
const noPriorityProject = ""

func priorityProjectFilterOn(issue string) string {
	return `(cardinality($2::text[]) = 0 or ` + issue + `.project_key = any($2::text[]))`
}

const priorityFaultRowColumns = `'key', i.key, 'title', i.title, 'project', i.project_key, 'status', i.status,
			'assignee', i.assignee, 'claimed_by', i.claimed_by, 'claimed_at', i.claimed_at, 'changed_at', i.updated_at`

const (
	priorityNewestEventTerm = "member_event"
	priorityBacklogListTerm = "backlog_listed"
)

var priorityStoredFaultTerms = `live_priorities as (
		select unnest($1::text[]) as id
	), unplaced as (
		select i.key, i.project_key, i.updated_at
		from issues i
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
			and ` + priorityProjectFilter + `
			and not exists (
				select 1
				from live_priorities p
				cross join lateral (
					select m.issue_key
					from priority_members m
					where m.priority_id = p.id and m.closed_at is null
						and m.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
						and ` + priorityProjectFilterOn("m") + `
					offset 0
				) placed
				where placed.issue_key = i.key
			)
	), backlog_origins as (
		select o.issue_key as key, p.id as priority
		from live_priorities p
		cross join lateral (
			select m.issue_key
			from priority_members m
			where m.priority_id = p.id and m.own and not m.inherited and m.closed_at is null
				and m.status in (` + store.QuoteLiterals(PriorityBacklogStatuses) + `)
				and ` + priorityProjectFilterOn("m") + `
			offset 0
		) o
	)`

var priorityReadQuery = `with recursive ` + priorityStoredFaultTerms + `, counts_by_state as (
		select p.id as priority, m.status, count(*) as open, count(*) filter (where m.claimed) as claimed,
		       coalesce(sum(open_asks.total), 0)::bigint as asks, 0::bigint as closed
		from live_priorities p
		cross join lateral (
			select m.issue_key, m.status, m.claimed
			from priority_members m
			where m.priority_id = p.id and m.closed_at is null
				and ` + priorityProjectFilterOn("m") + `
			offset 0
		) m
		left join (
			select a.issue_key, count(*) as total
			from ` + askrows.Unchecked(askrows.IssueKey, askrows.RowOpen) + ` a
			where a.row_open
			group by a.issue_key
		) open_asks on open_asks.issue_key = m.issue_key
		group by p.id, m.status
		union all
		select p.id, m.status, 0, 0, 0, count(*)
		from live_priorities p
		cross join lateral (
			select m.status
			from priority_members m
			where m.priority_id = p.id and m.closed_at >= now() - interval '` + priorityClosedWindow + `'
				and ` + priorityProjectFilterOn("m") + `
			offset 0
		) m
		group by p.id, m.status
	), newest_hours as (
		select p.id as priority, n.project_key, n.newest_event_hour
		from live_priorities p
		cross join lateral (
			select m.project_key, m.newest_event_hour
			from priority_members m
			where m.priority_id = p.id and m.newest_event_hour is not null
			order by m.project_key, m.newest_event_hour desc
			limit 1
		) n
		union all
		select previous.priority, n.project_key, n.newest_event_hour
		from newest_hours previous
		cross join lateral (
			select m.project_key, m.newest_event_hour
			from priority_members m
			where m.priority_id = previous.priority and m.newest_event_hour is not null
				and m.project_key > previous.project_key
			order by m.project_key, m.newest_event_hour desc
			limit 1
		) n
	), newest_by_project as (
		select h.priority, newest.last_event_at
		from newest_hours h
		cross join lateral (
			select max(m.last_event_at) as last_event_at
			from priority_members m
			where m.priority_id = h.priority and m.project_key = h.project_key
				and m.newest_event_hour = h.newest_event_hour
		) newest
		where ` + priorityProjectFilterOn("h") + `
	), member_unpaired as materialized (
		select p.id as priority, u.issue_key as key, u.last_seq
		from live_priorities p
		cross join lateral (
			select m.issue_key, m.last_seq
			from priority_members m
			where m.priority_id = p.id and m.newest_event_hour is null and m.last_seq > 0
				and ` + priorityProjectFilterOn("m") + `
			offset 0
		) u
	), ` + priorityNewestEventTerm + ` as materialized (
		select probed.key, probed.last_seq,
		       (select last_seq_event.created_at
		        from events last_seq_event
		        where last_seq_event.issue_key = probed.key and last_seq_event.seq = probed.last_seq) as created_at
		from (
			select distinct u.key, u.last_seq
			from member_unpaired u
		) probed
	), in_backlog as (
		select distinct o.key from backlog_origins o
	), ` + priorityBacklogListTerm + ` as (
		select p.key, moved.created_at as moved_at, moved.actor as moved_by
		from in_backlog p
		` + BacklogMoveLateral("p", "") + `
		order by moved.created_at desc nulls last, p.key collate "C" asc
		limit ` + strconv.Itoa(priorityFaultRows) + `
	), subjects as (
		select key from backlog_listed
	), ` + issuekit.IssueAdvancesTerms + priorityReadSelect(
	`counts_by_state counted`,
	`
			select dated.priority, max(dated.at) as newest_at
			from (
				select n.priority, n.last_event_at as at
				from newest_by_project n
				union all
				select u.priority, `+priorityNewestEventTerm+`.created_at
				from member_unpaired u
				join `+priorityNewestEventTerm+` on `+priorityNewestEventTerm+`.key = u.key
					and `+priorityNewestEventTerm+`.last_seq = u.last_seq
			) dated
			where dated.at is not null
			group by dated.priority`,
	`(
			           select listed.key from unplaced listed
			           order by listed.updated_at desc, listed.key collate "C" asc
			           limit `+strconv.Itoa(priorityFaultRows)+`
			         ) listed
			         join issues i on i.key = listed.key`,
	`listed`,
	`backlog_listed listed
			         join issues i on i.key = listed.key`)

func priorityReadSelect(counts, newest, unplaced, moved, parked string) string {
	return `
	select
		(select coalesce(jsonb_agg(jsonb_build_object(
		        'priority', counted.priority, 'status', counted.status, 'open', counted.open,
		        'claimed', counted.claimed, 'asks', counted.asks, 'closed', counted.closed)), '[]'::jsonb)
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
			'counts', (select coalesce(jsonb_object_agg(counted.priority, counted.total), '{}'::jsonb)
			           from (
			             select o.priority, count(*) as total
			             from backlog_origins o
			             group by o.priority
			           ) counted),
			'rows', (select coalesce(jsonb_agg(jsonb_build_object(` + priorityFaultRowColumns + `,
			           'advances', jsonb_build_array(` + issuekit.IssueAdvancesColumns + `),
			           'moved_at', ` + moved + `.moved_at, 'moved_by', ` + moved + `.moved_by)), '[]'::jsonb)
			         from ` + parked + `
			         ` + issuekit.IssueAdvancesJoin + `)) as parked`
}

var prioritySummaryQuery = `with ` + priorityStoredFaultTerms + `
	select (select count(*) from unplaced),
	       (select count(distinct key) from backlog_origins)`

func seenPriorityProjects(ctx context.Context, asked []string) []string {
	if !core.ViewerHidesRows(ctx) {
		return asked
	}
	viewer, _ := core.ViewerFrom(ctx)
	seen := viewer.Sees
	if len(asked) > 0 {
		seen = slices.DeleteFunc(slices.Clone(asked), func(project string) bool { return !slices.Contains(viewer.Sees, project) })
	}
	if len(seen) == 0 {
		return []string{noPriorityProject}
	}
	return seen
}

// readPriorities counts and lists the work of the projects that the caller of ctx sees, and of the
// named ones alone where projects names any.
func (s *Server) ReadPriorities(ctx context.Context, w http.ResponseWriter, projects []string, summary bool) (displaymodel.Priorities, int, error) {
	projects = seenPriorityProjects(ctx, projects)
	nodes, err := prioritystore.List(ctx, s.Deps.Store.Pool)
	if err != nil {
		return displaymodel.Priorities{}, 0, err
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
		if err := s.Deps.Store.Pool.QueryRow(ctx, prioritySummaryQuery, ids, projects).
			Scan(&body.WorkUnderNoPriority.Count, &body.PriorityWorkParked.Count); err != nil {
			return displaymodel.Priorities{}, 0, fmt.Errorf("count the work under no priority and the work in backlog or icebox: %w", err)
		}
		return body, len(nodes), nil
	}
	httpanswer.DeclareReadBound(w, priorityReadBound)
	var answer priorityReadAnswer
	if err := s.Deps.Store.Pool.SendBatch(ctx, priorityReadBatch(priorityReadQuery, ids, projects, &answer)).Close(); err != nil {
		return displaymodel.Priorities{}, 0, fmt.Errorf("read the work under the priorities: %w", err)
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
	withholdParkedAdvances(ctx, s.Deps.Store.Pool, body.PriorityWorkParked.Issues)
	return body, len(nodes), nil
}

func withholdParkedAdvances(ctx context.Context, q core.Queryer, parked []model.PriorityIssue) {
	issues := make([]*model.Issue, len(parked))
	for index, row := range parked {
		issues[index] = &model.Issue{Key: row.Key, Advances: row.Advances}
	}
	core.WithholdHiddenAdvances(ctx, q, issues...)
	for index, issue := range issues {
		parked[index].Advances = issue.Advances
	}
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
	Total  int                `json:"total"`
	Counts map[string]int     `json:"counts"`
	Rows   []priorityFaultRow `json:"rows"`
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

type priorityFaultAdvances issuekit.AdvancesScan

func (a *priorityFaultAdvances) UnmarshalJSON(raw []byte) error {
	var columns []json.RawMessage
	if err := json.Unmarshal(raw, &columns); err != nil {
		return err
	}
	targets := (*issuekit.AdvancesScan)(a).Targets()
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
		Advances:  (*issuekit.AdvancesScan)(&r.Advances).Resolve(),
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

var (
	PriorityBacklogStatuses = model.IssueStatusesParked
)

func BacklogMoveLateral(issue, gate string) string {
	if gate != "" {
		gate += `
			and `
	}
	return `left join lateral (
			select backlog_move_event.created_at, backlog_move_event.actor
			from events backlog_move_event
			where ` + gate + `backlog_move_event.issue_key = ` + issue + `.key and backlog_move_event.type = 'issue.updated'
				and backlog_move_event.payload->'changed' @> '"status"'::jsonb
				and backlog_move_event.payload->>'status' in (` + store.QuoteLiterals(PriorityBacklogStatuses) + `)
			order by backlog_move_event.seq desc
			limit 1
		) moved on true`
}
