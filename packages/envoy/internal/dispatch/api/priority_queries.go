// priority_queries.go is the read behind GET /api/v1/priorities and GET /api/v2/priorities.
// It takes two round trips: prioritystore.List reads the live priorities in rank order, then
// one statement reads the work and the faults for those ids. The priority_members projection
// holds every issue's own and inherited work, updated in the same transaction as its inputs.
// The read uses its indexes instead of walking the issue trees. Only the parked issues it lists
// climb their parents, to answer the same advances entries and revision as the issue routes.
//
// A summary (/api/v1's ?summary=true and /api/v2's limit=0 with no include=fault_issues)
// counts the two faults without reading the priority work or the fault details.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

// priorityInFlightStatuses are the four statuses work is running in, which is what the first
// fault reads: an issue standing in one of them advances a priority or is a fault. The page's
// "in flight" column adds exactly these four counts.
//
// priorityBacklogStatuses are the two the second fault reads: an issue that states a priority no
// issue above it carries and stands in either is work in backlog or icebox, whichever way it got
// there.
//
// Both are the lifecycle's own groupings (model.IssueStatusesInFlight, model.IssueStatusesParked)
// rather than a list of this file's own, because the seeded corpus reports the same two faults
// over the same two groupings (cmd/dispatch-seed) and the two readings have to ask one thing.
var (
	priorityInFlightStatuses = model.IssueStatusesInFlight
	priorityBacklogStatuses  = model.IssueStatusesParked
)

// priorityFaultRows is how many rows each fault list carries beside its whole count. The count is
// over every faulted issue and the rows are the newest of them, so a reader sees the size of the
// fault and the work it is newest on without the answer growing with the deployment.
const priorityFaultRows = 50

// priorityClosedWindow is how far back "closed recently" reaches, as an interval literal.
const priorityClosedWindow = "7 days"

// priorityNoneWritten is the sentence the answer carries when no priority is live: the route then
// answers 200 with an empty list rather than an error, and the page draws this.
const priorityNoneWritten = "No priority is live now, so the list is empty. Write one, then say which work advances it."

// sqlStringList writes values as the literal list an `in` clause takes. Its callers pass this
// file's own status constants and never a value a request carried, so nothing it writes comes
// from outside the binary.
func sqlStringList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "'" + value + "'"
	}
	return strings.Join(quoted, ", ")
}

// priorityProjectFilter narrows a read to the projects the request named ($2), over the
// projection or issue aliased `i`. An empty array reads every project. The live priorities
// belong to no project, so the filter does not narrow their list.
// The closed index does not cover project_key; the filter there runs after the time bound.
const priorityProjectFilter = `(cardinality($2::text[]) = 0 or i.project_key = any($2::text[]))`

// priorityFaultRowColumns are the columns of a fault row, as the jsonb object pairs that
// priorityFaultRow decodes, over the issue aliased `i`.
const priorityFaultRowColumns = `'key', i.key, 'title', i.title, 'project', i.project_key, 'status', i.status,
			'assignee', i.assignee, 'claimed_by', i.claimed_by, 'claimed_at', i.claimed_at, 'changed_at', i.updated_at`

// priorityBacklogListTerm names the full read's bounded list of parked keys, times and actors.
// It is materialized because both the issue-detail read and its advances read use those keys.
const priorityBacklogListTerm = "backlog_listed"

// priorityBacklogListCTE is the subplan name EXPLAIN gives the read of the newest moves.
const priorityBacklogListCTE = "CTE " + priorityBacklogListTerm

// priorityFaultTerms reads the two sets both forms count. Unplaced work is open and in flight,
// with no pair under a live priority. Scan the covering partial issues index in index order and
// anti-join the open projection rows. Parked work originates a priority: it states that
// priority and does not inherit it. Keep each such pair for the count by priority; the fault
// total and issue list count each issue only once.
var priorityFaultTerms = `unplaced as (
		select i.key, i.project_key, i.updated_at
		from (
			select i.key, i.project_key, i.updated_at
			from issues i
			where i.closed_at is null
				and i.status in (` + sqlStringList(priorityInFlightStatuses) + `)
				and ` + priorityProjectFilter + `
			order by i.updated_at desc, i.key
			offset 0
		) i
		where not exists (
			select 1
			from live_priorities p
			cross join lateral (
				select m.issue_key from priority_members m
				where m.priority_id = p.id and m.closed_at is null
					and m.status in (` + sqlStringList(priorityInFlightStatuses) + `)
				offset 0
			) placed
			where placed.issue_key = i.key
		)
	), backlog_origins as (
		select i.issue_key as key, p.id as priority
		from live_priorities p
		cross join lateral (
			select i.issue_key from priority_members i
			where i.priority_id = p.id and i.own and not i.carried and i.closed_at is null
				and i.status in (` + sqlStringList(priorityBacklogStatuses) + `)
				and ` + priorityProjectFilter + `
			offset 0
		) i
	)`

// priorityReadQuery reads the full body after the list of live priorities. The lateral reads
// bound each open and closed range to one priority before joining or counting its rows. Count
// asks by issue before joining them to open work, so several asks do not multiply an issue's
// open or claimed counts. Count recent closes under the status in which the issue closed.
//
// The newest-event index orders members by project and then by event time. The first row for
// each project holds its answer; the recursive term jumps to the next project without reading
// the rest of the members. The maximum of the selected projects is the priority's answer.
// The projection holds the event of the issue's last sequence, not necessarily its greatest
// timestamp: transaction start times can differ from the order in which appends commit.
//
// Only the rows that make the fault lists need issue details. Parked moves come from
// backlogMoveLateral: a missing move sorts last but does not remove the fault. Both lists cut
// ties by the key's bytes, the same order priorityFault.resolve uses.
var priorityReadQuery = `with recursive live_priorities as (
		select unnest($1::text[]) as id
	), ` + priorityFaultTerms + `, open_asks as (
		select a.issue_key, count(*) as total
		from asks a where a.state = 'open' and a.issue_key is not null
		group by a.issue_key
	), counts_by_state as (
		select p.id as priority, i.status, count(*) as open, count(*) filter (where i.claimed) as claimed,
		       coalesce(sum(a.total), 0)::bigint as asks, 0::bigint as closed
		from live_priorities p
		cross join lateral (
			select i.issue_key, i.status, i.claimed from priority_members i
			where i.priority_id = p.id and i.closed_at is null and ` + priorityProjectFilter + `
			offset 0
		) i
		left join open_asks a on a.issue_key = i.issue_key
		group by p.id, i.status
		union all
		select p.id, i.status, 0, 0, 0, count(*)
		from live_priorities p
		cross join lateral (
			select i.status from priority_members i
			where i.priority_id = p.id and i.closed_at >= now() - interval '` + priorityClosedWindow + `'
				and ` + priorityProjectFilter + `
			offset 0
		) i
		group by p.id, i.status
	), newest_by_project as (
		select p.id, n.project_key, n.newest_event_at
		from live_priorities p
		cross join lateral (
			select m.project_key, m.newest_event_at from priority_members m
			where m.priority_id = p.id
			order by m.project_key, m.newest_event_at desc nulls last
			limit 1
		) n
		union all
		select p.id, n.project_key, n.newest_event_at
		from newest_by_project p
		cross join lateral (
			select m.project_key, m.newest_event_at from priority_members m
			where m.priority_id = p.id and m.project_key > p.project_key
			order by m.project_key, m.newest_event_at desc nulls last
			limit 1
		) n
	), in_backlog as (
		select distinct key from backlog_origins
	), ` + priorityBacklogListTerm + ` as materialized (
		select p.key, moved.created_at as moved_at, moved.actor as moved_by
		from in_backlog p
		` + backlogMoveLateral("p", "") + `
		order by moved.created_at desc nulls last, p.key collate "C" asc
		limit ` + strconv.Itoa(priorityFaultRows) + `
	), subjects as (
		select key from backlog_listed
	), ` + issueAdvancesTerms + `
	select
		(select coalesce(jsonb_agg(jsonb_build_object(
		        'priority', counted.priority, 'status', counted.status, 'open', counted.open,
		        'claimed', counted.claimed, 'asks', counted.asks, 'closed', counted.closed)), '[]'::jsonb)
		 from counts_by_state counted) as counts,
		(select coalesce(jsonb_agg(jsonb_build_object('priority', newest.priority, 'at', newest.newest_at)), '[]'::jsonb)
		 from (
			select i.id as priority, max(i.newest_event_at) as newest_at
			from newest_by_project i where i.newest_event_at is not null and ` + priorityProjectFilter + `
			group by i.id
		 ) newest) as newest_events,
		jsonb_build_object(
			'total', (select count(*) from unplaced),
			'counts', (select coalesce(jsonb_object_agg(counted.project_key, counted.total), '{}'::jsonb)
			           from (select project_key, count(*) as total from unplaced group by project_key) counted),
			'rows', (select coalesce(jsonb_agg(jsonb_build_object(` + priorityFaultRowColumns + `)), '[]'::jsonb)
			         from (
			           select key from unplaced
			           order by updated_at desc, key collate "C" asc
			           limit ` + strconv.Itoa(priorityFaultRows) + `
			         ) listed
			         cross join lateral (
			           select i.* from issues i where i.key = listed.key offset 0
			         ) i)) as unplaced,
		jsonb_build_object(
			'total', (select count(*) from in_backlog),
			'counts', (select coalesce(jsonb_object_agg(counted.priority, counted.total), '{}'::jsonb)
			           from (
			             select o.priority, count(*) as total
			             from backlog_origins o
			             group by o.priority
			           ) counted),
			'rows', (select coalesce(jsonb_agg(jsonb_build_object(` + priorityFaultRowColumns + `,
			           'advances', jsonb_build_array(` + issueAdvancesColumns + `),
			           'moved_at', listed.moved_at, 'moved_by', listed.moved_by)), '[]'::jsonb)
			         from backlog_listed listed
			         cross join lateral (
			           select i.* from issues i where i.key = listed.key offset 0
			         ) i
			         ` + issueAdvancesJoin + `)) as parked`

// prioritySummaryQuery reads only the two fault totals. Distinct parked keys count once
// however many priorities an issue originates.
var prioritySummaryQuery = `with live_priorities as (
		select unnest($1::text[]) as id
	), ` + priorityFaultTerms + `
	select (select count(*) from unplaced),
	       (select count(distinct key) from backlog_origins)`

// backlogMoveLateral reads when the issue aliased `issue` was moved into `backlog` or `icebox` and
// who moved it, as `moved.created_at` and `moved.actor`: that issue's own newest `issue.updated`
// event whose payload names `status` in `changed` and whose status is one of the two. It is the
// one reading of the move, which the second fault (priorityReadQuery's backlog_listed) and the
// listing's `?moved=true` (issueSummaryJoins) both splice, so the two answer the same cells for
// one issue. An issue whose events do not reach back to the move answers both null.
//
// The lateral walks the partial index events_backlog_moves (migration 20261125131100), whose
// predicate is the lateral's own conditions on the event, backwards from the issue's newest move
// and stops at the first row, so a read costs the issues it is asked for rather than the table.
// gate, where it is not empty, is a condition the read runs under at all; it is written against
// the request's parameters and the outer issue alone, so the planner makes it a one-time filter
// above the index scan and a row it is false for reads no event.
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
				and e.payload->>'status' in (` + sqlStringList(priorityBacklogStatuses) + `)
			order by e.seq desc
			limit 1
		) moved on true`
}

// readPriorities answers the whole body of GET /api/v1/priorities: the priorities in rank order,
// the work under each, and the two faults, narrowed to `projects` where it is narrowed at all; and
// how many live priorities there are, which a summary's empty list does not say and GET
// /api/v2/priorities answers as its total.
//
// The second statement takes the live ids from prioritystore.List. With no live priorities
// there are no matching projection rows, so every open issue in flight is work under no priority.
func (s *server) readPriorities(ctx context.Context, projects []string, summary bool) (model.Priorities, int, error) {
	nodes, err := prioritystore.List(ctx, s.deps.Store.Pool)
	if err != nil {
		return model.Priorities{}, 0, err
	}
	body := model.Priorities{
		Priorities:          make([]model.PriorityRow, 0, len(nodes)),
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
		if err := s.deps.Store.Pool.QueryRow(ctx, prioritySummaryQuery, ids, projects).
			Scan(&body.WorkUnderNoPriority.Count, &body.PriorityWorkParked.Count); err != nil {
			return model.Priorities{}, 0, fmt.Errorf("count the work under no priority and the work in backlog or icebox: %w", err)
		}
		return body, len(nodes), nil
	}
	var answer priorityReadAnswer
	if err := s.deps.Store.Pool.QueryRow(ctx, priorityReadQuery, ids, projects).Scan(answer.targets()...); err != nil {
		return model.Priorities{}, 0, fmt.Errorf("read the work under the priorities: %w", err)
	}
	// Each priority is placed by its index in the answer's own slice rather than by a pointer
	// into it, which the appends below would leave behind the moment the slice grew.
	at := make(map[string]int, len(nodes))
	for _, node := range nodes {
		at[node.ID] = len(body.Priorities)
		body.Priorities = append(body.Priorities, model.PriorityRow{
			Priority: priorityFrom(node),
			Work:     model.PriorityWork{ByStatus: zeroPriorityStatusCounts()},
		})
	}
	answer.fill(&body, at)
	return body, len(nodes), nil
}

// zeroPriorityStatusCounts is a priority's status counts before any row is read: every status of
// the lifecycle at 0, so a reader adding the columns it draws finds each key whatever the work
// under the priority is, and a priority nothing advances answers zeros rather than an empty map.
func zeroPriorityStatusCounts() map[string]int {
	counts := make(map[string]int, len(model.IssueStatuses))
	for _, status := range model.IssueStatuses {
		counts[status] = 0
	}
	return counts
}

// priorityReadAnswer is priorityReadQuery's one row: its four jsonb columns, each decoded as the
// statement wrote it.
type priorityReadAnswer struct {
	counts   []priorityStatusCount
	newest   []priorityNewestEvent
	unplaced priorityFault
	parked   priorityFault
}

// targets are the row's scan targets, in the statement's column order.
func (a *priorityReadAnswer) targets() []any {
	return []any{&a.counts, &a.newest, &a.unplaced, &a.parked}
}

// priorityStatusCount is one row of the counts: the work under one priority that stands in one
// status.
type priorityStatusCount struct {
	Priority string `json:"priority"`
	Status   string `json:"status"`
	Open     int    `json:"open"`
	Claimed  int    `json:"claimed"`
	Asks     int    `json:"asks"`
	Closed   int    `json:"closed"`
}

// priorityNewestEvent is the newest event under one priority. A priority no issue advances
// answers no row and keeps its null.
type priorityNewestEvent struct {
	Priority string     `json:"priority"`
	At       *time.Time `json:"at"`
}

// fill places the answer on body, whose priorities `at` places by their id. A row naming a
// priority the list does not hold is dropped: the list and the statement are one snapshot each,
// and a priority deleted between them is one this answer no longer lists. Every time comes back
// in UTC, as the pool scans every timestamptz (store.scanTimestampsInUTC), whatever zone the
// session wrote it in.
func (a priorityReadAnswer) fill(body *model.Priorities, at map[string]int) {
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

// inUTC is the time t names, in UTC, and nil for none.
func inUTC(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}

// priorityFault is one fault as the statement answers it: the whole count, the counts by project
// or by priority, and the newest rows.
type priorityFault struct {
	Total  int                `json:"total"`
	Counts map[string]int     `json:"counts"`
	Rows   []priorityFaultRow `json:"rows"`
}

// priorityFaultRow is one row of a fault list as the statement answers it. The second fault
// carries five values more: the three `advances` columns every issue read answers
// (issueAdvancesColumns), as one array, and the two cells of the move into `backlog` or `icebox`.
// The first fault carries none of them: its rows advance no live priority, so their `advances` is
// the empty list a zero advancesScan answers.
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

// priorityFaultAdvances is a second-fault row's `advances` columns (issueAdvancesColumns), which
// the statement answers as one array of the three in advancesScan's order.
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

// resolve turns a row into the issue the fault list carries. An issue's claim is both of its
// claim columns or none (the issues_claim_complete constraint).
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

// resolve reads one fault: its whole count, its grouped counts and its rows.
//
// The rows are ordered again here, by the columns the statement cut its 50 on: jsonb_agg keeps
// no order of its own, so the order the answer carries is this one rather than the plan's. The
// key breaks a tie in both by its bytes, which is what strings.Compare reads and what the
// statement's `collate "C"` names, so the 50 the statement cut are the first 50 of this order
// whatever the database's collation. Left to the default collation, which on a deployment weighs
// punctuation last, the cut and this sort would be two orders, and where a tie straddles the cut
// (the issues in backlog or icebox whose move no event records all tie) the list would draw a row
// the order it answers puts after one it leaves out.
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

// comparePriorityTimes orders two move times newest first, with an issue whose events do not
// reach back to its move last: it stays in the list and stands after every issue whose move is
// recorded, which is where the statement's `nulls last` put it.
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
