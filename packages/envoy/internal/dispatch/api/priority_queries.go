// priority_queries.go is the read behind GET /api/v1/priorities and GET /api/v2/priorities: every
// live priority with the work that advances it, and the two faults. It is the query half of
// priorities.go, as issue_queries.go is of the issue routes. It writes neither `priority_nodes` nor
// `priority_tuples`, which prioritystore alone writes, nor `priority_members`, whose rows
// `priority_members_recompute` alone writes and whose stored issue values the triggers on `issues`
// update too (migrations 20261203101732 to 20261203101734 and 20261206010100 to
// 20261206010102). It reads them through prioritystore.List and through the SQL below.
// At an as-of cut it walks the `advances` relations through prioritystore.AdvancesTupleRead.
// The second fault's rows carry advances through issueAdvancesTerms, the issue inheritance walk.
//
// The body is two statements in two round trips. The priorities are prioritystore.List; then one
// statement (priorityReadQuery) reads the issues that advance each of those priorities from
// priority_members, with the issue fields that table stores on each row (priorityStoredFieldTerms),
// and answers the counts, the newest event under each priority and the two fault lists from those
// rows, as four jsonb columns of one row. At an as-of cut, it walks the `advances` relations
// instead (priorityReadWalkQuery, priorityMemberTerms). The projections hold only the present.
//
// A summary, /api/v1's `?summary=true` and /api/v2's limit=0 with no include=fault_issues
// (listPrioritiesV2), answers the two fault counts alone, so its one statement
// (prioritySummaryQuery, or prioritySummaryWalkQuery at a cut) counts the first fault from the
// open issues that stand in flight and the second from the relations' own issues in backlog or
// icebox, and reads nothing that fills a
// priority's row.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// A statement writes them as literals (store.QuoteLiterals): both are status constants, never a
// value a request carried, so nothing those literals hold comes from outside the binary.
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

// priorityMemberChildrenTerm is the name of the term of priorityMemberTerms that holds the
// (parent, child) pairs the walk steps through, and priorityMemberChildrenCTE the name EXPLAIN
// gives its plan. It is the one term of these statements that reads issues for the walk, so a
// test reads that read by the name below (TestThePrioritiesReadWalksIssuesOnceOnTheCorpus), and
// both statements spell the name from this constant, so a change of it moves the term and its
// two references together.
const (
	priorityMemberChildrenTerm = "member_children"
	priorityMemberChildrenCTE  = "CTE " + priorityMemberChildrenTerm
)

// priorityMemberTerms are the issues that advance each live priority ($1, the live priority ids),
// walked at an as-of cut (priorityReadWalkQuery, prioritySummaryWalkQuery).
//
// `members_seed` is the `advances` relation of every live priority as it stands now, one row per
// (issue, priority): the newest tuple of each pair, kept when it asserts the relation. It is
// bounded by the live ids rather than its answer: to_id is part of the `distinct on` key, so the
// two are the same rows and the narrowing cuts what the read sorts. A priority whose state is
// `gone` is no priority, and the work under it advances none. Each of its rows is an issue whose
// own row states a live priority, which is what the second fault climbs from
// (priorityBacklogTerms).
//
// `members_spread` (priorityMemberWalk) descends from each stated issue down the parent links:
// an issue advances a priority when its own row names it or when any issue on its parent chain
// does, written as one descent per request rather than one climb per issue, which is the shape
// issueAdvancesFilterTerms gives the same rule for the listing. A relation on a child places
// nothing above it, so nothing climbs. The descent is bounded by parentDepthCap, which no chain
// passes (refuseParentTooDeep), so a descendant the cap cuts off is one no chain could have
// reached anyway, and a raced reparent that ever committed a cycle still terminates.
//
// Each step steps through `member_children` (priorityMemberChildrenTerm), the (parent, child)
// pair of every issue that has a parent, read once and materialized, rather than through issues
// itself. A step written against issues is one read of the table under the plan made for the
// values, which sizes the walk from the relations of the live priorities and hashes issues once
// for it; under the generic plan it is not. The generic plan cannot know that $1 holds every live
// priority id: it sizes members_seed from the table's statistics alone, some 17 rows, and for a
// walk of so few rows a step written against issues probes issues_parent_key once for each row
// the walk makes. On production that probing read 67,676 shared buffers for the full read under
// the generic plan against the 12,827 of the plan made for its values; on the corpus of
// production's counts it ran 11,336 times, one for each row of the walk, for 33,093 shared
// buffers. Through the term the walk reads 3,401 buffers on the corpus under both plans, which is
// one read of the table, and on production the full read reads 20,986 shared buffers under the
// generic plan and 12,833 under the plan made for its values, the summary 9,461 under the generic
// plan. The term is materialized, and a scan of a materialized term reads its own rows through no
// index, so that fence keeps issues_parent_key off the step. The term's parent_key carries
// `collate "C"`, and the step joins the same rows a comparison in the default collation would: a
// non-default implicit collation on one side of a comparison decides it, and en_US is
// deterministic, so it holds two keys equal exactly when their bytes are
// (prioritystore.AdvancesChainOf says the same of its own start).
//
// `members` is distinct because an issue inherits the same priority from every issue above it
// that states it. It is materialized: every part of the full read takes its rows, so the walk runs
// once for the whole read.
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

// priorityMemberWalk is that descent on its own, the recursive term `members_spread` the terms
// above splice: one value, which both walking statements send. It is
// prioritystore.AdvancesMemberWalk stepping through priorityMemberChildrenTerm, the text the
// census of priority_members walks too (graphcensus.CensusPriorityMembers), so the census holds the
// table to the read's own rule. The plan tests read the walk from the plan of the statement the
// server sent, by the term's name, so they hold the walk the read runs and no copy of its text.
var priorityMemberWalk = prioritystore.AdvancesMemberWalk(priorityMemberChildrenTerm, parentDepthCap)

// priorityProjectFilter narrows a read to the projects the request named ($2), over the issue
// aliased `i`; a request that named none ($2 empty) reads every project. It narrows the counts and
// the two fault lists and never the list of priorities, which belongs to no project.
// priorityProjectFilterOn is the same narrowing over the row aliased issue that carries the issue's
// project_key: the reads over the stored fields (priorityReadQuery) narrow a row of
// priority_members by the project its row stores.
var priorityProjectFilter = priorityProjectFilterOn("i")

func priorityProjectFilterOn(issue string) string {
	return `(cardinality($2::text[]) = 0 or ` + issue + `.project_key = any($2::text[]))`
}

// priorityBacklogTerms are the terms that read the second fault's issues, after priorityMemberTerms:
// an open issue in `backlog` or `icebox` whose own row names a live priority that no issue above it
// carries, the rule the listing's `?own=true` reads through advancesOriginTerms. A child that only
// inherits a priority, or restates one an issue above it carries, is no fault.
//
// `backlog_keys` are the issues of `stated`, a term of (key, issue) rows over which `i` stands for
// the issue, that are open and stand in either status, and `backlog_stated` their own relations,
// the rows of members_seed they state. `backlog_above` climbs from those issues alone to every
// issue above them, bounded by parentDepthCap like every walk of the chain, so the climb costs
// those issues' chains rather than the work under every priority. `backlog_carried` is each
// priority an issue above one of them states, and `backlog_origins` each relation of
// `backlog_stated` that no such issue states too.
//
// It is the priorities read's own writing of advancesOriginTerms' rule, which the listing keeps
// for its own text: advancesOriginTerms tests each relation with a correlated `not exists` over
// the climb and the relations, and under the generic plan of the summary the planner ran that
// test for every relation before it kept the ones whose issues stand in backlog or icebox,
// scanning the relations again inside each test, which took most of the summary's time. Here the
// test is one anti-join against `backlog_carried`, from a climb of a few rows, over
// `backlog_stated`. `backlog_stated` is read once, in `backlog_origins`, so without
// `materialized` Postgres would fold it into that join; the fence keeps it a set of its own,
// narrowed to `backlog_keys` before the anti-join reads it.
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

// priorityFaultRowColumns are the columns of a fault row, as the jsonb object pairs that
// priorityFaultRow decodes, over the issue aliased `i`.
const priorityFaultRowColumns = `'key', i.key, 'title', i.title, 'project', i.project_key, 'status', i.status,
			'assignee', i.assignee, 'claimed_by', i.claimed_by, 'claimed_at', i.claimed_at, 'changed_at', i.updated_at`

// The terms of the full reads that a test holds on their own, and the names EXPLAIN gives their
// plans: the issues row of each member issue, read once for every part; the newest event's read of
// one event of each member issue; and the second fault's read of each listed issue's move.
// priorityReadWalkQuery defines all three under these constants, and priorityReadQuery,
// which reads no member_issue, defines member_event and backlog_listed alone. A
// test that reads a part's plan by the name below so reads the term the statement runs; the
// statement's own references to a term spell its name, and a constant changed alone leaves them
// naming a term the statement no longer defines, which Postgres refuses before it runs anything.
const (
	priorityMemberIssueTerm = "member_issue"
	priorityNewestEventTerm = "member_event"
	priorityBacklogListTerm = "backlog_listed"

	priorityMemberIssueCTE = "CTE " + priorityMemberIssueTerm
	priorityNewestEventCTE = "CTE " + priorityNewestEventTerm
	priorityBacklogListCTE = "CTE " + priorityBacklogListTerm
)

// priorityStoredFieldTerms read the membership and issue fields that priority_members stores,
// narrowed to the projects the request names. The triggers keep these fields equal to the
// issue's values in each write transaction. Counts, project filters, newest events and the
// second fault read these rows without reading the member issues.
var priorityStoredFieldTerms = `members as materialized (
		select m.issue_key as key, m.priority_id as priority, m.own, m.inherited,
		       m.status, m.closed_at, m.claimed, m.last_seq, m.last_event_at, m.last_event_at_seq
		from priority_members m
		where m.priority_id = any($1::text[])
			and ` + priorityProjectFilterOn("m") + `
	)`

// priorityStoredOriginTerms are the second fault's relations over the stored membership
// (`backlog_origins`): each relation of a live priority that an open issue in `backlog` or
// `icebox` states itself (`own`) and that no issue 1 to parentDepthCap links above it states too
// (not `inherited`), which is priorityBacklogTerms' rule read from the two flags the table stores
// rather than climbed, as the listing's `?own=true` reads it (issueAdvancesFilterTermsStored).
// The table's recompute sets `inherited` from the same climb over the same parent links, bounded
// the same way, so the two hold the same relations.
var priorityStoredOriginTerms = `backlog_origins as (
		select m.key, m.priority
		from members m
		where m.own and not m.inherited
			and m.closed_at is null
			and m.status in (` + store.QuoteLiterals(priorityBacklogStatuses) + `)
	)`

// priorityReadQuery is the full read of the present over priority_members and its stored fields.
// Its four columns hold the counts, newest events and two faults. It reads issues only for
// values the projection does not store: open issues in flight under no priority and fault rows.
//
// `member_event` is the event of last_seq of each member issue whose stored pair does not name it
// (last_event_at_seq is not last_seq, or the pair is null): the probe of the unique
// (issue_key, seq) of events (events_issue_key_seq_key) that priorityNewestEventTerms makes where
// the issues row's pair does not name it, made once for each such issue however many priorities
// it advances, since the rows of one issue hold one last_seq. The rows hold the issue's own values
// (the triggers of 20261206010101 write them at the commit of each write, whichever build writes),
// so it probes no issue in steady state. In a roll it probes the
// issues an append of a release before 20261125143901 left with its pair behind, for each of which
// it reads the event of its last_seq. `unplaced` is the open issues in flight that the project
// filter keeps and that no member issue is, read through the partial index of the open issues in
// flight (issues_in_flight_projects, migration 20261207080200), whose predicate its conditions
// imply, with an anti-join to `members`.
//
// `member_counts` is the counts and the newest event in one pass over `members`: one row per
// (priority, status) with the open, claimed and recently closed pairs from the stored fields, the
// open asks on the open ones, and the newest event of the pairs whose issue has one (last_seq > 0,
// `evented`), each the time of its issue's event of last_seq as priorityNewestEventTerms takes it:
// the stored pair's time where it names that event, and member_event's probe where it does not.
// The newest event under a priority is the greatest event time of its evented rows. Open asks
// are counted by issue through the partial asks_open(issue_key) index or a scan of open asks,
// then joined to the members.
//
// The second fault reads its relations from the stored flags (priorityStoredOriginTerms).
// Its distinct issues form in_backlog. backlog_listed reads their newest moves and keeps at
// most priorityFaultRows rows. Each fault's issue rows are read by key only after its list
// is cut to priorityFaultRows.
var priorityReadQuery = `with recursive ` + priorityStoredFieldTerms + `, ` + priorityNewestEventTerm + ` as materialized (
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
		select m.priority, m.status,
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
		group by m.priority, m.status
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
	), ` + issueAdvancesTerms + priorityReadSelect(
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
			         join issues i on i.key = listed.key`)

// priorityReadWalkQuery is the full read at an as-of cut, over priorityMemberTerms.
// member_issue joins distinct member keys to issues. The planner hashes one read of issues;
// collate "C" keeps the generic plan from probing issues_pkey once per member.
// unplaced scans open issues in flight that no member is. priorityReadParts reads the
// second fault and builds the same four columns as priorityReadQuery.
var priorityReadWalkQuery = `with recursive ` + priorityMemberTerms + `, ` + priorityMemberIssueTerm + ` as materialized (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at,
		       i.closed_at, i.last_seq, i.last_event_at, i.last_event_at_seq
		from (select distinct key collate "C" as key from members) m
		join issues i on i.key = m.key
		where ` + priorityProjectFilter + `
	), ` + priorityNewestEventTerms() + `, unplaced as (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at` + priorityUnplacedFrom + `
	), ` + priorityReadParts

// priorityUnplacedFrom is the from and where of `unplaced` in priorityReadWalkQuery and
// priorityReadQuery: the open issues in flight that the project filter keeps and that no member
// issue is. Each read keeps its own select list above it.
var priorityUnplacedFrom = `
		from issues i
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
			and ` + priorityProjectFilter + `
			and not exists (select 1 from members m where m.key = i.key)`

// priorityNewestEventTerms reads each member issue's newest-event pair at a cut.
// Where the pair does not name last_seq, it probes that event's time instead.
func priorityNewestEventTerms() string {
	return priorityNewestEventTerm + ` as materialized (
		select member_issue.key,
		       case when member_issue.last_event_at_seq = member_issue.last_seq then member_issue.last_event_at
		            else (select last_seq_event.created_at
		                  from events last_seq_event
		                  where last_seq_event.issue_key = member_issue.key and last_seq_event.seq = member_issue.last_seq)
		       end as created_at
		from member_issue
		where member_issue.last_seq > 0
	)`
}

// priorityReadParts reads the walking query's second fault and its four answer columns.
// All joins to member_issue use member keys.
var priorityReadParts = priorityBacklogTerms(`members_seed s join member_issue i on i.key = s.key`) + `, in_backlog as (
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
	), ` + issueAdvancesTerms + priorityReadSelect(
	`(
			select m.priority, i.status,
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
			group by m.priority, i.status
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
	`backlog_listed i`)

// priorityReadSelect is the one select of the full reads (priorityReadQuery, priorityReadParts):
// the four jsonb columns priorityReadAnswer decodes, in its order, over the parts each read writes
// its own way. counts is the from of the counts, a relation `counted` of one row per (priority,
// status) with its open, claimed, asks and closed; newest is the select of the newest event under
// each priority that has one, as (priority, newest_at); unplaced is the from of the first fault's
// rows, its newest priorityFaultRows of `unplaced`, with each issue's columns under `i`; and parked
// is the from of the second fault's rows, the rows of backlog_listed under the name moved, which
// carry the move's two cells, with each issue's columns under `i`.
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
			           'advances', jsonb_build_array(` + issueAdvancesColumns + `),
			           'moved_at', ` + moved + `.moved_at, 'moved_by', ` + moved + `.moved_by)), '[]'::jsonb)
			         from ` + parked + `
			         ` + issueAdvancesJoin + `)) as parked`
}

// prioritySummaryWalkQuery is the whole summary over the walk: the two fault counts the navigation
// rail reads, after the one walk of the member issues (priorityMemberTerms), sent where
// priorityReadWalkQuery is. The first is from one scan of the open issues that stand in flight,
// each joined to the member issues: one that no member is counts. The keys of `members` are
// distinct before the join, so an issue that advances several priorities counts once. The second
// is the issues of the second fault's climb (priorityBacklogTerms), from the relations' own issues
// that the project filter keeps, each counted once however many priorities it originates.
var prioritySummaryWalkQuery = `with recursive ` + priorityMemberTerms + `, ` +
	priorityBacklogTerms(`members_seed s join issues i on i.key = s.key and `+priorityProjectFilter) + prioritySummaryCounts

// prioritySummaryCounts is the two counts of prioritySummaryWalkQuery and prioritySummaryQuery,
// from one scan of the open issues in flight that the project filter keeps, each joined to the
// distinct keys of `members`, and the distinct issues of `backlog_origins`.
var prioritySummaryCounts = `
	select count(*) filter (where member_key.key is null),
	       (select count(distinct key) from backlog_origins)
	from issues i
	left join (select distinct key from members) member_key on member_key.key = i.key
	where i.closed_at is null
		and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
		and ` + priorityProjectFilter

// prioritySummaryQuery is the whole summary over the stored membership and the fields it stores
// (priorityStoredFieldTerms), sent where priorityReadQuery is: the same two counts. The first is
// from one scan of the open issues that stand in flight and that the project filter keeps, each
// joined to the distinct keys of `members`, as prioritySummaryWalkQuery counts it. The second is
// the issues of the second fault's relations read from the stored flags
// (priorityStoredOriginTerms), so the summary climbs no parent link and its scan of issues
// reads only the open issues in flight.
var prioritySummaryQuery = `with recursive ` + priorityStoredFieldTerms + `, ` + priorityStoredOriginTerms + prioritySummaryCounts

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
				and e.payload->>'status' in (` + store.QuoteLiterals(priorityBacklogStatuses) + `)
			order by e.seq desc
			limit 1
		) moved on true`
}

// readsPresentProjection says whether a read can use the present-only projections.
// At a cut, priority_members and issue_resolved have no shadow, so their readers keep the walk.
func readsPresentProjection(ctx context.Context) bool {
	_, atCut := asof.CutFrom(ctx)
	return !atCut
}

// readPriorities answers the whole body of GET /api/v1/priorities: the priorities in rank order,
// the work under each, and the two faults, narrowed to `projects` where it is narrowed at all; and
// how many live priorities there are, which a summary's empty list does not say and GET
// /api/v2/priorities answers as its total.
//
// It is two round trips: prioritystore.List, then the statement of the requested form.
// A read of the present takes priority_members and its stored issue fields (priorityReadQuery,
// prioritySummaryQuery). At an as-of cut it walks (priorityReadWalkQuery,
// prioritySummaryWalkQuery). A summary reads no fault row and fills no priority's row.
// A deployment that has written no priority sends an empty
// list of ids, so the statement reads no member issue and every open issue in flight is work under
// no priority.
func (s *server) readPriorities(ctx context.Context, projects []string, summary bool) (displaymodel.Priorities, int, error) {
	read, summarize := priorityReadQuery, prioritySummaryQuery
	if !readsPresentProjection(ctx) {
		read, summarize = priorityReadWalkQuery, prioritySummaryWalkQuery
	}
	nodes, err := prioritystore.List(ctx, s.deps.Store.Pool)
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
		if err := s.deps.Store.Pool.QueryRow(ctx, summarize, ids, projects).
			Scan(&body.WorkUnderNoPriority.Count, &body.PriorityWorkParked.Count); err != nil {
			return displaymodel.Priorities{}, 0, fmt.Errorf("count the work under no priority and the work in backlog or icebox: %w", err)
		}
		return body, len(nodes), nil
	}
	var answer priorityReadAnswer
	if err := s.deps.Store.Pool.QueryRow(ctx, read, ids, projects).Scan(answer.targets()...); err != nil {
		return displaymodel.Priorities{}, 0, fmt.Errorf("read the work under the priorities: %w", err)
	}
	// Each priority is placed by its index in the answer's own slice rather than by a pointer
	// into it, which the appends below would leave behind the moment the slice grew.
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
