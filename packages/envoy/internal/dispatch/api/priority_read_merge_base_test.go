//go:build !race

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The read below this change (R2 of dispatch://INFRA-5791): GET /api/v1/priorities as
// readPriorities answered it at prioritiesReadMergeBase, the commit this branch is built on,
// frozen here letter for letter. It holds readPriorities, the text of both statements it sends,
// prioritystore.List's among them, every term those texts splice (priorityMemberTerms,
// priorityProjectFilter, priorityBacklogTerms, backlogMoveLateral, issueAdvancesTerms,
// prioritystore.AdvancesTupleRead, priorityFaultRowColumns, the status lists, the depth cap and
// the window), and everything that reads the one row back (priorityReadAnswer with its fill and
// its counts and newest events, priorityFault with its row and that row's advances,
// zeroPriorityStatusCounts, inUTC, comparePriorityTimes, advancesScan, and prioritystore's
// scanNode and priorityFrom). Each is that commit's code with its name prefixed by mergeBase and
// each constant it read written out as the value it held there. Nothing here reads the package's
// own constants, which move with the change and would carry a break into both sides. When the
// base of this branch moves, the copy is frozen again at the new base.
//
// The copy is read once, by TestThePrioritiesReadAnswersAsTheMergeBaseAnswers.

// prioritiesReadMergeBase is the commit the copy below is frozen at: main, on which this branch is
// built.
const prioritiesReadMergeBase = "3fdec8380aaa7dc613dc93a52e6b3e4be01b1ae5"

var (
	mergeBasePriorityInFlightStatuses = []string{"in_progress", "testing", "needs_review", "retro"}
	mergeBasePriorityBacklogStatuses  = []string{"icebox", "backlog"}
)

// mergeBaseIssueStatuses is model.IssueStatuses at the merge base, which
// mergeBaseZeroPriorityStatusCounts reads.
var mergeBaseIssueStatuses = []string{"triage", "icebox", "backlog", "todo", "in_progress", "testing", "needs_review", "retro", "done"}

const mergeBasePriorityFaultRows = 50

const mergeBasePriorityClosedWindow = "7 days"

const mergeBasePriorityNoneWritten = "No priority is live now, so the list is empty. Write one, then say which work advances it."

// mergeBaseParentDepthCapSQL is parentDepthCapSQL at the merge base: refs.IssueDepthCap, 32.
const mergeBaseParentDepthCapSQL = "32"

func mergeBaseSQLStringList(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = "'" + value + "'"
	}
	return strings.Join(quoted, ", ")
}

// mergeBaseAdvancesTupleRead is prioritystore.AdvancesTupleRead at the merge base, with
// KindIssue, RelationAdvances and KindPriority written out.
func mergeBaseAdvancesTupleRead(columns, narrow string) string {
	return `select distinct on (t.from_id, t.to_id) t.from_id, t.to_id` + columns + `
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances'
			and t.to_kind = 'priority'
			` + narrow + `
		order by t.from_id, t.to_id, t.seq desc`
}

// mergeBasePriorityListQuery is prioritystore.List's statement at the merge base, with
// nodeColumns, KindPriority and rankKey written out; its one argument is StateLive.
const mergeBasePriorityListQuery = `
		select kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event
		from priority_nodes
		where kind = 'priority' and state = $1
		order by attributes->>'rank' collate "C", id
	`

// mergeBasePriorityMemberTerms is priorityMemberTerms at the merge base, with
// priorityMemberChildrenTerm and priorityMemberWalk written out: the (parent, child) pairs of
// issues read once, the relations of the live priorities ($1) read from the tuple log, and the
// descent from each stated issue down the parent links, each step joining those pairs on
// parent_key.
var mergeBasePriorityMemberTerms = `member_children as materialized (
		select parent_key collate "C" as parent_key, key from issues where parent_key is not null
	), members_seed as (
		select newest.from_id as key, newest.to_id as priority
		from (
			` + mergeBaseAdvancesTupleRead(`, t.asserted`, `and t.to_id = any($1::text[])`) + `
		) newest
		where newest.asserted
	), members_spread as (
		select s.key, s.priority, 0 as depth from members_seed s
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m join member_children c on c.parent_key = m.key
		where m.depth < ` + mergeBaseParentDepthCapSQL + `
	), members as materialized (
		select distinct key, priority from members_spread
	)`

const mergeBasePriorityProjectFilter = `(cardinality($2::text[]) = 0 or i.project_key = any($2::text[]))`

// mergeBasePriorityBacklogTerms is priorityBacklogTerms at the merge base, with the status list
// and the depth cap written out.
func mergeBasePriorityBacklogTerms(stated string) string {
	return `backlog_keys as (
		select distinct s.key
		from ` + stated + `
		where i.closed_at is null
			and i.status in (` + mergeBaseSQLStringList(mergeBasePriorityBacklogStatuses) + `)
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
		where p.parent_key is not null and a.depth < ` + mergeBaseParentDepthCapSQL + `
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

const mergeBasePriorityFaultRowColumns = `'key', i.key, 'title', i.title, 'project', i.project_key, 'status', i.status,
			'assignee', i.assignee, 'claimed_by', i.claimed_by, 'claimed_at', i.claimed_at, 'changed_at', i.updated_at`

// mergeBasePriorityReadQuery is priorityReadQuery at the merge base: the whole body of the full
// read but the priorities themselves, as one statement over one walk, answering four jsonb
// columns of one row.
var mergeBasePriorityReadQuery = `with recursive ` + mergeBasePriorityMemberTerms + `, member_issue as materialized (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at,
		       i.closed_at, i.last_seq, i.last_event_at, i.last_event_at_seq
		from (select distinct key collate "C" as key from members) m
		join issues i on i.key = m.key
		where ` + mergeBasePriorityProjectFilter + `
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
			and i.status in (` + mergeBaseSQLStringList(mergeBasePriorityInFlightStatuses) + `)
			and ` + mergeBasePriorityProjectFilter + `
			and not exists (select 1 from members m where m.key = i.key)
	), ` + mergeBasePriorityBacklogTerms(`members_seed s join member_issue i on i.key = s.key`) + `, in_backlog as (
		select p.key, p.title, p.project_key, p.status, p.assignee, p.claimed_by, p.claimed_at, p.updated_at
		from member_issue p
		where p.key in (select key from backlog_origins)
	), backlog_listed as (
		select p.*, moved.created_at as moved_at, moved.actor as moved_by
		from in_backlog p
		` + mergeBaseBacklogMoveLateral("p", "") + `
		order by moved.created_at desc nulls last, p.key collate "C" asc
		limit ` + strconv.Itoa(mergeBasePriorityFaultRows) + `
	), subjects as (
		select key from backlog_listed
	), ` + mergeBaseIssueAdvancesTerms + `
	select
		(select coalesce(jsonb_agg(jsonb_build_object(
		        'priority', counted.priority, 'status', counted.status, 'open', counted.open,
		        'claimed', counted.claimed, 'asks', counted.asks, 'closed', counted.closed)), '[]'::jsonb)
		 from (
			select m.priority, i.status,
			       count(*) filter (where i.closed_at is null) as open,
			       count(*) filter (where i.closed_at is null and i.claimed_by is not null) as claimed,
			       coalesce(sum(open_asks.total) filter (where i.closed_at is null), 0)::bigint as asks,
			       count(*) filter (where i.closed_at >= now() - interval '` + mergeBasePriorityClosedWindow + `') as closed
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
			'rows', (select coalesce(jsonb_agg(jsonb_build_object(` + mergeBasePriorityFaultRowColumns + `)), '[]'::jsonb)
			         from (
			           select * from unplaced
			           order by updated_at desc, key collate "C" asc
			           limit ` + strconv.Itoa(mergeBasePriorityFaultRows) + `
			         ) i)) as unplaced,
		jsonb_build_object(
			'total', (select count(*) from in_backlog),
			'counts', (select coalesce(jsonb_object_agg(counted.priority, counted.total), '{}'::jsonb)
			           from (
			             select o.priority, count(*) as total
			             from backlog_origins o
			             group by o.priority
			           ) counted),
			'rows', (select coalesce(jsonb_agg(jsonb_build_object(` + mergeBasePriorityFaultRowColumns + `,
			           'advances', jsonb_build_array(` + mergeBaseIssueAdvancesColumns + `),
			           'moved_at', i.moved_at, 'moved_by', i.moved_by)), '[]'::jsonb)
			         from backlog_listed i
			         ` + mergeBaseIssueAdvancesJoin + `)) as parked`

// mergeBasePrioritySummaryQuery is prioritySummaryQuery at the merge base: the two fault counts,
// after the one walk.
var mergeBasePrioritySummaryQuery = `with recursive ` + mergeBasePriorityMemberTerms + `, ` +
	mergeBasePriorityBacklogTerms(`members_seed s join issues i on i.key = s.key and `+mergeBasePriorityProjectFilter) + `
	select count(*) filter (where member_key.key is null),
	       (select count(distinct key) from backlog_origins)
	from issues i
	left join (select distinct key from members) member_key on member_key.key = i.key
	where i.closed_at is null
		and i.status in (` + mergeBaseSQLStringList(mergeBasePriorityInFlightStatuses) + `)
		and ` + mergeBasePriorityProjectFilter

func mergeBaseBacklogMoveLateral(issue, gate string) string {
	if gate != "" {
		gate += `
			and `
	}
	return `left join lateral (
			select e.created_at, e.actor
			from events e
			where ` + gate + `e.issue_key = ` + issue + `.key and e.type = 'issue.updated'
				and e.payload->'changed' @> '"status"'::jsonb
				and e.payload->>'status' in (` + mergeBaseSQLStringList(mergeBasePriorityBacklogStatuses) + `)
			order by e.seq desc
			limit 1
		) moved on true`
}

const mergeBaseIssueAdvancesColumns = `coalesce(advances.ids, '{}'), coalesce(advances.revision, 0), coalesce(advances.inherited, '{}')`

// mergeBaseIssueAdvancesTerms is issueAdvancesTerms at the merge base, which
// prioritystore.AdvancesTermsJoining writes over issueAdvancesWalk and AdvancesLiveJoin, with the
// walk, the join, KindPriority and StateLive written out.
var mergeBaseIssueAdvancesTerms = `advances_chain as (
		select s.key as start, s.key as issue_key, 0 as depth
		from subjects s
		union all
		select c.start, p.parent_key, c.depth + 1
		from advances_chain c join issues p on p.key = c.issue_key
		where p.parent_key is not null and c.depth < ` + mergeBaseParentDepthCapSQL + `
	), advances_current as (
		` + mergeBaseAdvancesTupleRead(`, t.seq, t.asserted`, `and t.from_id in (select issue_key from advances_chain)`) + `
	), advances as (
		select c.start as issue_key,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as ids,
		       coalesce(max(cu.seq) filter (where c.depth = 0), 0) as revision,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited
		from advances_chain c
		left join advances_current cu on cu.from_id = c.issue_key
		left join priority_nodes live on live.kind = 'priority' and live.id = cu.to_id
			and live.state = 'live'
		group by c.start
	)`

const mergeBaseIssueAdvancesJoin = `left join advances on advances.issue_key = i.key`

func (s *server) mergeBaseReadPriorities(ctx context.Context, projects []string, summary bool) (model.Priorities, int, error) {
	nodes, err := mergeBaseListPriorities(ctx, s.deps.Store.Pool)
	if err != nil {
		return model.Priorities{}, 0, err
	}
	body := model.Priorities{
		Priorities:          make([]model.PriorityRow, 0, len(nodes)),
		WorkUnderNoPriority: model.WorkUnderNoPriority{ByProject: map[string]int{}, Issues: []model.PriorityIssue{}},
		PriorityWorkParked:  model.PriorityWorkParked{ByPriority: map[string]int{}, Issues: []model.PriorityIssue{}},
	}
	if len(nodes) == 0 {
		body.Empty = mergeBasePriorityNoneWritten
	}
	ids := make([]string, 0, len(nodes))
	for _, node := range nodes {
		ids = append(ids, node.ID)
	}

	if summary {
		if err := s.deps.Store.Pool.QueryRow(ctx, mergeBasePrioritySummaryQuery, ids, projects).
			Scan(&body.WorkUnderNoPriority.Count, &body.PriorityWorkParked.Count); err != nil {
			return model.Priorities{}, 0, fmt.Errorf("count the work under no priority and the work in backlog or icebox: %w", err)
		}
		return body, len(nodes), nil
	}
	var answer mergeBasePriorityReadAnswer
	if err := s.deps.Store.Pool.QueryRow(ctx, mergeBasePriorityReadQuery, ids, projects).Scan(answer.targets()...); err != nil {
		return model.Priorities{}, 0, fmt.Errorf("read the work under the priorities: %w", err)
	}
	at := make(map[string]int, len(nodes))
	for _, node := range nodes {
		at[node.ID] = len(body.Priorities)
		body.Priorities = append(body.Priorities, model.PriorityRow{
			Priority: mergeBasePriorityFrom(node),
			Work:     model.PriorityWork{ByStatus: mergeBaseZeroPriorityStatusCounts()},
		})
	}
	answer.fill(&body, at)
	return body, len(nodes), nil
}

// mergeBaseListPriorities is prioritystore.List at the merge base.
func mergeBaseListPriorities(ctx context.Context, q prioritystore.Queryer) ([]prioritystore.Node, error) {
	rows, err := q.Query(ctx, mergeBasePriorityListQuery, "live")
	if err != nil {
		return nil, fmt.Errorf("read the live priorities: %w", err)
	}
	defer rows.Close()
	var nodes []prioritystore.Node
	for rows.Next() {
		node, err := mergeBaseScanNode(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live priorities: %w", err)
	}
	return nodes, nil
}

// mergeBaseScanNode is prioritystore's scanNode at the merge base.
func mergeBaseScanNode(row pgx.Row) (prioritystore.Node, error) {
	var node prioritystore.Node
	var attributes, madeBy []byte
	if err := row.Scan(&node.Kind, &node.ID, &node.Supertag, &node.Visibility, &node.State,
		&attributes, &node.MadeAt, &madeBy, &node.SourceEvent); err != nil {
		return prioritystore.Node{}, err
	}
	if err := json.Unmarshal(attributes, &node.Attributes); err != nil {
		return prioritystore.Node{}, fmt.Errorf("decode attributes of priority %s: %w", node.ID, err)
	}
	if err := json.Unmarshal(madeBy, &node.MadeBy); err != nil {
		return prioritystore.Node{}, fmt.Errorf("decode writer of priority %s: %w", node.ID, err)
	}
	return node, nil
}

// mergeBasePriorityFrom is priorityFrom at the merge base, with the attribute names written out.
func mergeBasePriorityFrom(node prioritystore.Node) model.Priority {
	title, _ := node.Attribute("title")
	description, _ := node.Attribute("description")
	owner, _ := node.Attribute("owner")
	order, _ := node.Attribute("rank")
	return model.Priority{
		ID:          node.ID,
		Title:       title,
		Description: description,
		Owner:       owner,
		Rank:        order,
		State:       node.State,
		MadeAt:      node.MadeAt,
		MadeBy:      node.MadeBy,
	}
}

func mergeBaseZeroPriorityStatusCounts() map[string]int {
	counts := make(map[string]int, len(mergeBaseIssueStatuses))
	for _, status := range mergeBaseIssueStatuses {
		counts[status] = 0
	}
	return counts
}

// mergeBasePriorityReadAnswer is priorityReadAnswer at the merge base: the statement's four jsonb
// columns, each decoded as the statement wrote it.
type mergeBasePriorityReadAnswer struct {
	counts   []mergeBasePriorityStatusCount
	newest   []mergeBasePriorityNewestEvent
	unplaced mergeBasePriorityFault
	parked   mergeBasePriorityFault
}

func (a *mergeBasePriorityReadAnswer) targets() []any {
	return []any{&a.counts, &a.newest, &a.unplaced, &a.parked}
}

type mergeBasePriorityStatusCount struct {
	Priority string `json:"priority"`
	Status   string `json:"status"`
	Open     int    `json:"open"`
	Claimed  int    `json:"claimed"`
	Asks     int    `json:"asks"`
	Closed   int    `json:"closed"`
}

type mergeBasePriorityNewestEvent struct {
	Priority string     `json:"priority"`
	At       *time.Time `json:"at"`
}

func (a mergeBasePriorityReadAnswer) fill(body *model.Priorities, at map[string]int) {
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
			body.Priorities[index].Work.NewestEventAt = mergeBaseInUTC(newest.At)
		}
	}
	count, counts, issues := a.unplaced.resolve(false)
	body.WorkUnderNoPriority = model.WorkUnderNoPriority{Count: count, ByProject: counts, Issues: issues}
	count, counts, issues = a.parked.resolve(true)
	body.PriorityWorkParked = model.PriorityWorkParked{Count: count, ByPriority: counts, Issues: issues}
}

func mergeBaseInUTC(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	utc := t.UTC()
	return &utc
}

type mergeBasePriorityFault struct {
	Total  int                         `json:"total"`
	Counts map[string]int              `json:"counts"`
	Rows   []mergeBasePriorityFaultRow `json:"rows"`
}

type mergeBasePriorityFaultRow struct {
	Key       string                         `json:"key"`
	Title     string                         `json:"title"`
	Project   string                         `json:"project"`
	Status    string                         `json:"status"`
	Assignee  *string                        `json:"assignee"`
	ClaimedBy *model.Actor                   `json:"claimed_by"`
	ClaimedAt *time.Time                     `json:"claimed_at"`
	ChangedAt time.Time                      `json:"changed_at"`
	Advances  mergeBasePriorityFaultAdvances `json:"advances"`
	MovedAt   *time.Time                     `json:"moved_at"`
	MovedBy   *model.Actor                   `json:"moved_by"`
}

type mergeBasePriorityFaultAdvances mergeBaseAdvancesScan

func (a *mergeBasePriorityFaultAdvances) UnmarshalJSON(raw []byte) error {
	var columns []json.RawMessage
	if err := json.Unmarshal(raw, &columns); err != nil {
		return err
	}
	targets := (*mergeBaseAdvancesScan)(a).targets()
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

func (r mergeBasePriorityFaultRow) resolve() model.PriorityIssue {
	issue := model.PriorityIssue{
		Key:       r.Key,
		Title:     r.Title,
		Project:   r.Project,
		Status:    r.Status,
		Assignee:  r.Assignee,
		ChangedAt: r.ChangedAt.UTC(),
		Advances:  (*mergeBaseAdvancesScan)(&r.Advances).resolve(),
		MovedAt:   mergeBaseInUTC(r.MovedAt),
		MovedBy:   r.MovedBy,
	}
	if r.ClaimedBy != nil && r.ClaimedAt != nil {
		issue.Claim = &model.IssueClaim{Actor: *r.ClaimedBy, At: r.ClaimedAt.UTC()}
	}
	return issue
}

func (f mergeBasePriorityFault) resolve(parked bool) (int, map[string]int, []model.PriorityIssue) {
	issues := make([]model.PriorityIssue, 0, len(f.Rows))
	for _, row := range f.Rows {
		issues = append(issues, row.resolve())
	}
	slices.SortFunc(issues, func(a, b model.PriorityIssue) int {
		if parked {
			if order := mergeBaseComparePriorityTimes(a.MovedAt, b.MovedAt); order != 0 {
				return order
			}
		} else if order := b.ChangedAt.Compare(a.ChangedAt); order != 0 {
			return order
		}
		return strings.Compare(a.Key, b.Key)
	})
	return f.Total, f.Counts, issues
}

func mergeBaseComparePriorityTimes(a, b *time.Time) int {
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

type mergeBaseAdvancesScan struct {
	ids       []string
	revision  int64
	inherited []string
}

func (a *mergeBaseAdvancesScan) targets() []any { return []any{&a.ids, &a.revision, &a.inherited} }

func (a *mergeBaseAdvancesScan) resolve() []model.IssueAdvance {
	entries := make([]model.IssueAdvance, 0, len(a.ids)+len(a.inherited))
	own, inherited := a.ids, a.inherited
	for len(own) > 0 || len(inherited) > 0 {
		if len(own) > 0 && (len(inherited) == 0 || own[0] <= inherited[0]) {
			if len(inherited) > 0 && inherited[0] == own[0] {
				inherited = inherited[1:]
			}
			entries = append(entries, model.IssueAdvance{ID: own[0], Inherited: false})
			own = own[1:]
			continue
		}
		entries = append(entries, model.IssueAdvance{ID: inherited[0], Inherited: true})
		inherited = inherited[1:]
	}
	return entries
}

// TestThePrioritiesReadAnswersAsTheMergeBaseAnswers holds the priorities read to R2 of
// dispatch://INFRA-5791: it answers, byte for byte, what the read below this change answers (the
// frozen copy above). On the corpus of production's counts (seedPrioritiesReadCorpus) and on a
// store that holds no live priority, it makes each of the six requests a client can send - the
// full read and the summary, each with no project, with the largest project and with the two
// largest named - of the server, and holds the bytes it writes to the bytes the copy's answer
// encodes to as the route encodes it. A comparison of two empty answers proves nothing, so on the
// corpus the copy's answer with no project named must hold the counts the corpus was built to
// hold (holdReadCorpusAnswer), and each named project must hold work under a priority.
//
// On the corpus it compares in each of the three states of the newest-event pairs
// (mergeBaseCorpusStates), one subtest each, in order: after the fill, every pair null, and after
// an append of the release before. Before the first, it holds the fill (holdNewestEventFill). In
// each state, and on the store with no live priority, it compares on the three paths of the read
// (mergeBaseReadPaths), each against the one answer of the copy: over the stored membership and its
// fields, both fills done; over the stored membership with the fields from issues, the fill of the
// fields not done; and over the walk, the fill of priority_members not done.
//
// The two parts, the subtests "the corpus" and "a store with no live priority", run beside each
// other. Each has a database of its own: the corpus a clone of its template
// (seedPrioritiesReadCorpus), and the store with no live priority a clone of storetest.Open's
// template that seedNoLivePriority writes. Neither reads or writes the other's. The corpus is a
// parallel subtest too, so it starts after the parent's body returns, beside the other part.
func TestThePrioritiesReadAnswersAsTheMergeBaseAnswers(t *testing.T) {
	t.Parallel()
	t.Run("the corpus", func(t *testing.T) {
		t.Parallel()
		corpus := seedPrioritiesReadCorpus(t)
		t.Log(corpus.census)
		corpus.census.hold(t)
		requireReadCorpusJITOff(t, corpus.database, "the merge base's comparison")
		t.Logf("the read below this change is readPriorities at %s, frozen in priority_read_merge_base_test.go", prioritiesReadMergeBase)
		holdNewestEventFill(t, corpus.database)

		largest := readCorpusLargestProjects(t, corpus.database, 2)
		for _, state := range mergeBaseCorpusStates {
			t.Run(state.name, func(t *testing.T) {
				// Not parallel: each state's setup makes it from the one before on the one clone
				// (mergeBaseCorpusStates), so the three run one after another, in order.
				if state.setup != nil {
					state.setup(t, corpus.database)
				}
				compareReadsWithMergeBase(t, corpus.database, "the corpus "+state.name, [][]string{{}, largest[:1], largest}, func(form prioritiesReadForm, projects []string, want model.Priorities) {
					switch {
					case len(projects) == 0:
						holdReadCorpusAnswer(t, want, form, "the read below this change")
					case want.PriorityWorkParked.Count == 0:
						t.Errorf("%s with %s answers no parked work in the read below this change, so its comparison proves little", form.called, projectsNamed(projects))
					}
				})
			})
		}
	})
	t.Run("a store with no live priority", func(t *testing.T) {
		t.Parallel()
		empty := seedNoLivePriority(t)
		compareReadsWithMergeBase(t, empty.database, "a store with no live priority", [][]string{{}, empty.projects[:1], empty.projects}, func(form prioritiesReadForm, projects []string, want model.Priorities) {
			if want.Empty != mergeBasePriorityNoneWritten || len(want.Priorities) != 0 {
				t.Errorf("%s with %s on a store with no live priority answers %d priorities and empty %q in the read below this change, want none and the sentence saying why",
					form.called, projectsNamed(projects), len(want.Priorities), want.Empty)
			}
			if want.WorkUnderNoPriority.Count == 0 {
				t.Errorf("%s with %s on a store with no live priority counts no work under none in the read below this change, so its comparison proves little", form.called, projectsNamed(projects))
			}
		})
	})
}

// mergeBaseReadPaths are the three ways readPriorities reads the member issues, which
// TestThePrioritiesReadAnswersAsTheMergeBaseAnswers compares on each store and in each state, each
// named by what the two fills' records read for the comparison: from priority_members and the
// fields it stores once both fills have recorded themselves done (priorityReadQuery,
// prioritySummaryQuery); from priority_members with the fields from issues once the fill of the
// membership has and the fill of the fields has not (priorityReadIssuesQuery,
// prioritySummaryIssuesQuery); and by the walk before the fill of the membership has
// (priorityReadWalkQuery, prioritySummaryWalkQuery), where the fields' record is not read.
// compareReadsWithMergeBase opens a server for each in this order, so it writes each record not done
// after every server that reads it done has read it: a server that reads a record not done reads it
// again while it reads not done, and reads not done for as long as it serves.
var mergeBaseReadPaths = []struct {
	name            string
	members, fields bool
}{
	{"over the stored membership and its fields", true, true},
	{"over the stored membership with the fields from issues", true, false},
	{"over the walk", false, false},
}

// mergeBaseCorpusStates are the three states of the corpus's newest-event pairs that
// TestThePrioritiesReadAnswersAsTheMergeBaseAnswers compares the two reads in, each made by its
// setup from the one before:
//
//   - after the fill, the steady state, as the corpus is seeded: the read takes each newest event
//     from the issue row;
//   - every pair null, as on a store before 20261125144002 fills it: the read probes the event of
//     last_seq of each member issue;
//   - after an append of the release before: the fill again (fillNewestEventPairs), then, for one
//     member issue of each live priority, what QueueAppendWithLogins of the release before
//     20261125143901 writes (appendAsTheReleaseBefore). Its pair then names the seq before
//     last_seq, and its event of last_seq is the newest of every priority it advances, which only
//     the probe reads.
var mergeBaseCorpusStates = []struct {
	name  string
	setup func(t *testing.T, database *store.Store)
}{
	{"after the fill", nil},
	{"with every pair null", func(t *testing.T, database *store.Store) {
		t.Helper()
		// Rewrites the 15,771 issues with statement_timeout off; the reads under test keep the role's default.
		if err := storetest.WithoutStatementTimeout(context.Background(), database.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(context.Background(), `update issues set last_event_at = null, last_event_at_seq = null`)
			return err
		}); err != nil {
			t.Fatalf("null every newest-event pair: %v", err)
		}
	}},
	{"after an append of the release before", func(t *testing.T, database *store.Store) {
		t.Helper()
		fillNewestEventPairs(t, database)
		appendAsTheReleaseBefore(t, database)
	}},
}

// holdNewestEventFill holds the corpus to what 20261125144002's fill leaves, before any state is
// read: every issue with last_seq > 0 holds last_event_at_seq = last_seq and the created_at of its
// event of last_seq as last_event_at, and every issue with last_seq = 0 holds both null. It
// prints how many issues hold a pair at all, which is every issue the corpus wrote with an event:
// the file writes the pair of each issue it writes and the fill writes the pair of each issue the
// COPY wrote, which the census counts on its own (readCorpusCensus.filled). It fails on each row
// that breaks the rule, naming the first of them.
func holdNewestEventFill(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var paired int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where last_event_at is not null or last_event_at_seq is not null`).Scan(&paired); err != nil {
		t.Fatalf("count the issues that hold a newest-event pair: %v", err)
	}
	t.Logf("after the fill, %d issues hold a newest-event pair", paired)
	rows, err := database.Pool.Query(ctx, `
		select i.key, i.last_seq, i.last_event_at_seq, i.last_event_at, e.created_at
		from issues i
		left join events e on e.issue_key = i.key and e.seq = i.last_seq
		where (i.last_seq > 0 and (i.last_event_at_seq is distinct from i.last_seq or i.last_event_at is distinct from e.created_at))
		   or (i.last_seq = 0 and (i.last_event_at is not null or i.last_event_at_seq is not null))
		order by i.key collate "C"
	`)
	if err != nil {
		t.Fatalf("read the pairs the fill left: %v", err)
	}
	var unnamed, unknown []string
	for rows.Next() {
		var key string
		var lastSeq int64
		var pairSeq *int64
		var pairAt, eventAt *time.Time
		if err := rows.Scan(&key, &lastSeq, &pairSeq, &pairAt, &eventAt); err != nil {
			rows.Close()
			t.Fatalf("read a pair the fill left: %v", err)
		}
		row := fmt.Sprintf("%s (last_seq %d, pair seq %v at %v, its event of last_seq at %v)", key, lastSeq, pointedTo(pairSeq), pointedTo(pairAt), pointedTo(eventAt))
		if lastSeq > 0 {
			unnamed = append(unnamed, row)
		} else {
			unknown = append(unknown, row)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the pairs the fill left: %v", err)
	}
	if len(unnamed) > 0 {
		t.Errorf("after the fill, %d issues with an event hold a pair that does not name their event of last_seq, want 0: %s", len(unnamed), firstRows(unnamed))
	}
	if len(unknown) > 0 {
		t.Errorf("after the fill, %d issues with no event hold a pair, want both null: %s", len(unknown), firstRows(unknown))
	}
}

// pointedTo is what p points to, and "null" for nil, as a failure names a column.
func pointedTo[T any](p *T) string {
	if p == nil {
		return "null"
	}
	return fmt.Sprint(*p)
}

// firstRows is the first ten of rows, and how many more there are.
func firstRows(rows []string) string {
	const shown = 10
	if len(rows) <= shown {
		return strings.Join(rows, "; ")
	}
	return strings.Join(rows[:shown], "; ") + fmt.Sprintf("; and %d more", len(rows)-shown)
}

// appendAsTheReleaseBefore writes, for one member issue of each live priority - the first by key
// that states its relation (priorityCorpusSeed) - what QueueAppendWithLogins of the release before
// 20261125143901 writes: an event at last_seq + 1 and the row's new last_seq and updated_at, in one
// statement, with the pair left as it was. Each event's created_at is later than every event of
// the corpus, one minute apart, so it is the newest event of every priority its issue advances.
// It holds that each such issue's pair then names the seq before its last_seq.
func appendAsTheReleaseBefore(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	ids := livePriorityIDs(t, database)
	seedKeys, seedIDs := priorityCorpusSeed(t, database, ids)
	picked := map[string]bool{}
	var appended []string
	for index, key := range seedKeys {
		if picked[seedIDs[index]] {
			continue
		}
		picked[seedIDs[index]] = true
		if slices.Contains(appended, key) {
			continue
		}
		appended = append(appended, key)
	}
	if len(picked) != len(ids) {
		t.Fatalf("the corpus states a relation for %d of its %d live priorities, want each", len(picked), len(ids))
	}
	var newest time.Time
	if err := database.Pool.QueryRow(ctx, `select max(created_at) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the corpus's newest event: %v", err)
	}
	for minutes, key := range appended {
		at := newest.Add(time.Duration(minutes+1) * time.Minute)
		if _, err := database.Pool.Exec(ctx, `
			with appended as (
				insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
				select i.key, i.last_seq + 1, 'comment.created', '{"kind":"user","id":"alice"}'::jsonb, '{}'::jsonb, false, $2::timestamptz, $2::timestamptz
				from issues i
				where i.key = $1
				returning issue_key, seq, created_at
			)
			update issues set last_seq = appended.seq, updated_at = greatest(issues.updated_at, appended.created_at)
			from appended where issues.key = appended.issue_key
		`, key, at); err != nil {
			t.Fatalf("append to %s as the release before does: %v", key, err)
		}
	}
	var behind int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where key = any($1::text[]) and last_event_at_seq = last_seq - 1`, appended).Scan(&behind); err != nil {
		t.Fatalf("read the appended issues' pairs: %v", err)
	}
	if behind != len(appended) {
		t.Fatalf("after an append of the release before to %d issues, %d hold a pair a seq behind last_seq, want each", len(appended), behind)
	}
	t.Logf("appended an event as the release before does to %d member issues, one for each of the %d live priorities: %v", len(appended), len(ids), appended)
}

// compareReadsWithMergeBase makes each form of the read with each list of projects of three servers
// over database, one for each of mergeBaseReadPaths, and holds the bytes each writes to those of
// the frozen copy's answer over the same database, encoded as the route encodes it (WriteJSON).
// For each path in turn it writes the two fills' records to that path's values before the server's
// first read, opens the server, and holds that the server reads the records so
// (priorityMembersFilled, requirePriorityMembersFieldsRead), which picks the statements it sends: a
// server that reads a record done keeps that answer for its life, and nothing writes a record done
// after a server reads it not done. The copy reads no path, so it answers each form and list once
// for every server, each line names the path, and check is handed the copy's answer of each, to
// hold it to what the store was built to hold.
func compareReadsWithMergeBase(t *testing.T, database *store.Store, over string, projectLists [][]string, check func(prioritiesReadForm, []string, model.Priorities)) {
	t.Helper()
	ctx := context.Background()
	type path struct {
		over    string
		handler http.Handler
	}
	paths := make([]path, 0, len(mergeBaseReadPaths))
	for _, read := range mergeBaseReadPaths {
		for _, record := range []struct {
			table string
			done  bool
		}{{"priority_members_fill", read.members}, {"priority_members_fields_fill", read.fields}} {
			if _, err := database.Pool.Exec(ctx, `update `+record.table+` set done = $1`, record.done); err != nil {
				t.Fatalf("write %s done = %t over %s: %v", record.table, record.done, over, err)
			}
		}
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database)})
		requirePriorityMembersRead(t, served, read.members, read.fields, over)
		paths = append(paths, path{over: over + ", " + read.name, handler: handler})
	}
	frozen := directServer(Deps{Store: database})
	for _, form := range prioritiesReadForms {
		for _, projects := range projectLists {
			target := form.target(projects)
			want, _, err := frozen.mergeBaseReadPriorities(ctx, slices.Clone(projects), form.summary)
			if err != nil {
				t.Fatalf("read %s with the read below this change over %s: %v", target, over, err)
			}
			encoded := httptest.NewRecorder()
			WriteJSON(encoded, http.StatusOK, want)
			wanted := encoded.Body.Bytes()
			for _, path := range paths {
				response := dispatchRequest(t, path.handler, http.MethodGet, target, nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("read %s over %s: status=%d body=%.300s", target, path.over, response.Code, response.Body.String())
				}
				got := response.Body.Bytes()
				t.Logf("%s with %s over %s: the server answers %d bytes, sha256 %x; the read below this change %d bytes, sha256 %x",
					form.called, projectsNamed(projects), path.over, len(got), sha256.Sum256(got), len(wanted), sha256.Sum256(wanted))
				if !bytes.Equal(got, wanted) {
					t.Errorf("%s with %s over %s answers %d bytes, sha256 %x, want the read below this change's %d bytes, sha256 %x; the first JSON path where they differ: %s",
						form.called, projectsNamed(projects), path.over, len(got), sha256.Sum256(got), len(wanted), sha256.Sum256(wanted), firstJSONDifference(got, wanted))
				}
			}
			check(form, projects, want)
		}
	}
}

// projectsNamed is how a line names the projects a request named.
func projectsNamed(projects []string) string {
	switch len(projects) {
	case 0:
		return "no project"
	case 1:
		return "project " + projects[0]
	default:
		return "projects " + strings.Join(projects[:len(projects)-1], ", ") + " and " + projects[len(projects)-1]
	}
}

// firstJSONDifference is the first path, in document order with an object's keys in byte order,
// at which the JSON answers got and want hold different values, with the two values there.
func firstJSONDifference(got, want []byte) string {
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		return fmt.Sprintf("none: the answer is no JSON (%v)", err)
	}
	if err := json.Unmarshal(want, &b); err != nil {
		return fmt.Sprintf("none: the read below this change's answer is no JSON (%v)", err)
	}
	path, at, wanted := jsonDifference("$", a, b)
	if path == "" {
		return "none: the two answers hold the same values in other bytes"
	}
	describe := func(value any) string {
		encoded, _ := json.Marshal(value)
		return fmt.Sprintf("%.200s", encoded)
	}
	return fmt.Sprintf("%s (the server answers %s, the read below this change %s)", path, describe(at), describe(wanted))
}

// jsonDifference walks a and b together from path and answers the first path at which they
// differ, with the two values there, or "" where they hold the same values.
func jsonDifference(path string, a, b any) (string, any, any) {
	switch wanted := b.(type) {
	case map[string]any:
		got, isObject := a.(map[string]any)
		if !isObject {
			return path, a, b
		}
		keys := make([]string, 0, len(wanted)+len(got))
		for key := range wanted {
			keys = append(keys, key)
		}
		for key := range got {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			if differs, at, want := jsonDifference(path+"."+key, got[key], wanted[key]); differs != "" {
				return differs, at, want
			}
		}
		return "", nil, nil
	case []any:
		got, isList := a.([]any)
		if !isList {
			return path, a, b
		}
		for index := range min(len(got), len(wanted)) {
			if differs, at, want := jsonDifference(fmt.Sprintf("%s[%d]", path, index), got[index], wanted[index]); differs != "" {
				return differs, at, want
			}
		}
		if len(got) != len(wanted) {
			return fmt.Sprintf("%s[%d]", path, min(len(got), len(wanted))), len(got), len(wanted)
		}
		return "", nil, nil
	default:
		if !reflect.DeepEqual(a, b) {
			return path, a, b
		}
		return "", nil, nil
	}
}

// noLivePriority is a deployment that holds no live priority: two projects, work in flight and
// parked in each, and one priority that is gone with relations to it still asserted, so the work
// under it advances none.
type noLivePriority struct {
	database *store.Store
	projects []string
}

// seedNoLivePriority writes that deployment, with JIT off on its connections as on the corpus's,
// and runs the fill of priority_members over it (fillPriorityMembers), as a deployment's boot does.
func seedNoLivePriority(t *testing.T) noLivePriority {
	t.Helper()
	database := withJITOff(t, storetest.Open(t))
	at := time.Now().UTC().Add(-48 * time.Hour)
	projects := []string{"EMPA", "EMPB"}
	statuses := []string{"in_progress", "testing", "needs_review", "retro", "backlog", "icebox", "todo", "triage"}
	projectRows, issueRows, eventRows, tuples := [][]any{}, [][]any{}, [][]any{}, [][]any{}
	for place, project := range projects {
		for number := 1; number <= len(statuses); number++ {
			key := seededIssueKey(project, number)
			status := statuses[(number-1+place)%len(statuses)]
			var parent *string
			if number > 1 {
				above := seededIssueKey(project, 1)
				parent = &above
			}
			written := at.Add(time.Duration(place*len(statuses)+number) * time.Minute)
			issueRows = append(issueRows, seededIssueRow{
				key: key, project: project, number: number, title: "Work " + key, status: status, parent: parent,
				rank: seededRank(number), at: written, lastSeq: 2,
			}.values())
			eventRows = append(eventRows,
				seededEvent(key, 1, "issue.created", seededIssuePayload(t, "todo"), written),
				seededEvent(key, 2, "issue.updated", seededIssuePayload(t, status, "status"), written.Add(time.Minute)))
		}
		projectRows = append(projectRows, seededProject(project, len(statuses), at))
		tuples = append(tuples, seededAdvancesTuple(seededIssueKey(project, 1), "priority-gone", at))
	}
	gone := seededPriorityNode(t, "priority-gone", "A priority that is gone", "What it was for.", "alice", "a0001", at)
	gone[slices.Index(seededNodeColumns, "state")] = prioritystore.StateGone
	copySeededRows(t, database, "projects", seededProjectColumns, projectRows)
	copySeededRows(t, database, "issues", seededIssueColumns, issueRows)
	copySeededRows(t, database, "events", seededEventColumns, eventRows)
	copySeededRows(t, database, "priority_nodes", seededNodeColumns, [][]any{gone})
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, tuples)
	fillPriorityMembers(t, database)
	settleSpeedCorpus(t, database)
	return noLivePriority{database: database, projects: projects}
}
