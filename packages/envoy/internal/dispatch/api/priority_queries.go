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

// priorityStoredFaultTerms are the terms that both statements over the stored membership and the
// issue fields it stores open with (priorityReadQuery, prioritySummaryQuery): the live priorities,
// and the two faults read from priority_members through the table's partial indexes. No term holds
// the member rows. The triggers on `issues` and the table's one writer of rows keep the fields of
// each row (migration 20261206010100) equal to its issue's in the transaction of each write,
// whichever build writes, and the fill of the fields (store.FillPriorityMembersFields) wrote them
// into the rows stored before, so once that fill has recorded itself done
// (priorityMembersFieldsFilled) a read takes them from the row and reads no issues row for them.
//
// `live_priorities` is the live priority ids ($1), one row each. Each read of priority_members here
// and in priorityReadQuery is a lateral read under one of them, which `offset 0` keeps a subquery
// of its own: it reads the range of that priority in a partial index whose predicate its
// conditions imply, under the plan made for the values and under the generic plan alike, so a part
// costs the rows it counts and no other row of the priority.
//
// `unplaced` is the first fault: the open issues in flight that the project filter keeps, read
// through the partial index of the open issues in flight (issues_in_flight_projects, migration
// 20261207080200), whose predicate its conditions imply and which holds each issue's project for
// the filter, less each issue an open row in flight of a live priority names, read from
// priority_members_open (20261218171512) as a range of its status under each priority. A row holds
// its issue's status, close and project, so every row that names an open issue in flight is open,
// in flight and of that issue's project: those are every row the anti-join must find, and it
// reads no row of another status or with a close. The summary counts it from the index alone; the
// full read takes updated_at from each issue's row too, for its order.
//
// `backlog_origins` is the second fault's relations: each row of a live priority whose issue is
// open in `backlog` or `icebox`, states the priority itself (`own`) and inherits it from no issue 1
// to parentDepthCap links above it (not `inherited`), which is priorityBacklogTerms' rule read from
// the two flags the table stores rather than climbed, as the listing's `?own=true` reads it
// (issueAdvancesFilterTermsStored), read from priority_members_origins (20261218171516), whose
// predicate is those conditions. The table's recompute sets `inherited` from the same climb over
// the same parent links, bounded the same way, so the two hold the same relations.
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
				and m.status in (` + store.QuoteLiterals(priorityBacklogStatuses) + `)
				and ` + priorityProjectFilterOn("m") + `
			offset 0
		) o
	)`

// priorityReadQuery is the full read over the stored membership and the values it stores, which
// readPriorities sends once both fills of priority_members have recorded themselves done. It
// answers what priorityReadIssuesQuery answers, in the same four columns, and reads issues only
// for what the table does not store: the open issues in flight under no priority, and the rows
// the two fault lists show. It reads no issues row of a member issue. Each part reads the rows of
// priority_members it counts or dates through a partial index whose predicate its conditions
// imply, under one live priority at a time (priorityStoredFaultTerms): the open rows, the rows
// closed recently, one row of each project for the newest event, and the parked origins, and no
// other row. No term holds the member rows: a term of every member row of the live priorities,
// which every part reads, costs each read every member row, and at ten times the corpus's members
// its grouping of the counts spills to disk (TestThePrioritiesReadAtTenTimesTheMembers holds the
// read's time there).
//
// `counts_by_state` is the counts: one row per (priority, status) of the open rows, with those of
// them a session holds and the open asks on them, read from priority_members_open
// (20261218171512); and one per (priority, status) of the rows that closed inside
// priorityClosedWindow, read from priority_members_closed (20261218171513) as the range of the
// window under each priority. priorityReadAnswer.fill adds each row onto its priority's status, so
// the two rows of one (priority, status) answer what one row of both counts would. A status whose
// rows all closed before the window answers no row, where a count over every row answers one of
// zeros: each status of the lifecycle starts at 0 (zeroPriorityStatusCounts), so the two answer
// the same. The open asks are every open ask counted by its issue, read through the partial
// asks_open(issue_key) where state = 'open' or a scan of the open ones, and joined to the open
// rows alone.
//
// The newest event under a priority is the time of each member issue's event of last_seq over its
// rows that have one (last_seq > 0), the greatest of them, as priorityNewestEventTerms takes it:
// the stored pair's time where it names that event, and the event's own where it does not.
// `newest_by_project` reads the first: priority_members_newest (20261218171514) holds each row
// whose pair names its last_seq, by priority and project and newest first within a project, so the
// term reads the first entry under each live priority and then, from each project, the first entry
// of the next project up, one entry for each (priority, project) pair, and the select keeps the
// projects the request names. `member_unpaired` is the rows whose pair does not name last_seq (the
// pair is behind it or null), read from priority_members_unpaired (20261218171515), which holds
// those rows alone: none in steady state, and in a roll the rows of each issue an append of a
// release before 20261125143901 left with its pair behind. It is materialized because the probe
// and the newest event both read it. `member_event` is the event of last_seq of each issue of
// those rows: the probe of the unique (issue_key, seq) of events (events_issue_key_seq_key) that
// priorityNewestEventTerms makes where the issues row's pair does not name it, made once for each
// such issue however many priorities it advances, since the rows of one issue hold one last_seq,
// and in steady state never. Its fence keeps the join to member_unpaired from moving below the
// probe. A priority none of whose rows in the projects named has a time answers no row and keeps
// its null.
//
// The second fault's relations are read from the stored flags (`backlog_origins`), so the read
// climbs no parent link for them, and `in_backlog` is their distinct issues. `backlog_listed`
// reads the move of each, as priorityReadIssuesQuery's does, and keeps the newest
// priorityFaultRows; the rows of each list are read from issues by key, at most priorityFaultRows a
// list, for the columns a fault row shows, so no other issue's wide columns are read. The first
// fault's rows are cut by the order priorityReadIssuesQuery cuts them in, from the updated_at
// `unplaced` carries, before their issues rows are read.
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
			from asks a
			where a.state = 'open'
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
	), newest_by_project as (
		select p.id as priority, n.project_key, n.last_event_at
		from live_priorities p
		cross join lateral (
			select m.project_key, m.last_event_at
			from priority_members m
			where m.priority_id = p.id and m.last_seq > 0 and m.last_event_at_seq = m.last_seq
			order by m.project_key, m.last_event_at desc nulls last
			limit 1
		) n
		union all
		select previous.priority, n.project_key, n.last_event_at
		from newest_by_project previous
		cross join lateral (
			select m.project_key, m.last_event_at
			from priority_members m
			where m.priority_id = previous.priority and m.last_seq > 0 and m.last_event_at_seq = m.last_seq
				and m.project_key > previous.project_key
			order by m.project_key, m.last_event_at desc nulls last
			limit 1
		) n
	), member_unpaired as materialized (
		select p.id as priority, u.issue_key as key, u.last_seq
		from live_priorities p
		cross join lateral (
			select m.issue_key, m.last_seq
			from priority_members m
			where m.priority_id = p.id and m.last_seq > 0 and m.last_event_at_seq is distinct from m.last_seq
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
		` + backlogMoveLateral("p", "") + `
		order by moved.created_at desc nulls last, p.key collate "C" asc
		limit ` + strconv.Itoa(priorityFaultRows) + `
	), subjects as (
		select key from backlog_listed
	), ` + issueAdvancesTerms + priorityReadSelect(
	`counts_by_state counted`,
	`
			select dated.priority, max(dated.at) as newest_at
			from (
				select n.priority, n.last_event_at as at
				from newest_by_project n
				where `+priorityProjectFilterOn("n")+`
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

var priorityReadWalkQuery = `with recursive ` + priorityMemberTerms + `, ` + priorityMemberIssueTerm + ` as materialized (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at,
		       i.closed_at, i.last_seq, i.last_event_at, i.last_event_at_seq
		from (select distinct key collate "C" as key from members) m
		join issues i on i.key = m.key
		where ` + priorityProjectFilter + `
	), ` + priorityNewestEventTerms(``) + `, unplaced as (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at
		from issues i
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
			and ` + priorityProjectFilter + `
			and not exists (select 1 from members m where m.key = i.key)
	), ` + priorityReadParts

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

var prioritySummaryWalkQuery = `with recursive ` + priorityMemberTerms + `, ` +
	priorityBacklogTerms(`members_seed s join issues i on i.key = s.key and `+priorityProjectFilter) + `
	select count(*) filter (where member_key.key is null),
	       (select count(distinct key) from backlog_origins)
	from issues i
	left join (select distinct key from members) member_key on member_key.key = i.key
	where i.closed_at is null
		and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
		and ` + priorityProjectFilter

var prioritySummaryIssuesQuery = `with recursive ` + priorityStoredMemberTerms + `, open_issue as materialized (
		select i.key, i.status, i.closed_at
		from issues i
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(slices.Concat(priorityInFlightStatuses, priorityBacklogStatuses)) + `)
			and ` + priorityProjectFilter + `
	), ` + priorityBacklogTerms(`members_seed s join open_issue i on i.key = s.key`) + `
	select count(*) filter (where member_key.key is null),
	       (select count(distinct key) from backlog_origins)
	from open_issue i
	left join (select distinct key from members) member_key on member_key.key = i.key
	where i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)`

// prioritySummaryQuery is the whole summary over the stored membership and the fields it stores,
// sent where priorityReadQuery is: the same two counts, of the two faults of
// priorityStoredFaultTerms. The first is how many open issues in flight the project filter keeps
// that no open row in flight of a live priority names, the second how many distinct issues
// originate a live priority in backlog or icebox, each counted once however many priorities it
// originates. It reads priority_members through priority_members_open and
// priority_members_origins alone, one live priority at a time, climbs no parent link, and reads of
// issues only what issues_in_flight_projects holds, where prioritySummaryIssuesQuery's scan reads
// the open issues in backlog and icebox too, for the climb's seeds. The count takes none of
// `unplaced`'s columns, so under the generic plan, which cannot fold the project filter away for
// an empty $2, it tests project_key in that index too and reads the index alone, as the plan made
// for the values does.
var prioritySummaryQuery = `with ` + priorityStoredFaultTerms + `
	select (select count(*) from unplaced),
	       (select count(distinct key) from backlog_origins)`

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
	return s.priorityMembers.done(ctx, s.clock(), func(ctx context.Context) (bool, error) {
		return store.PriorityMembersFill.Done(ctx, s.deps.Store.Pool)
	},
		"dispatch: read whether the priority_members fill is finished; the priorities read walks the issues until a read answers")
}

func (s *server) priorityMembersFieldsFilled(ctx context.Context) bool {
	return s.priorityMembersFields.done(ctx, s.clock(), func(ctx context.Context) (bool, error) {
		return store.PriorityMembersFieldsFill.Done(ctx, s.deps.Store.Pool)
	},
		"dispatch: read whether the priority_members fields fill is finished; the priorities read takes the fields from issues until a read answers")
}

func (s *server) priorityMembersOrderFilled(ctx context.Context) bool {
	return s.priorityMembersOrder.done(ctx, s.clock(), func(ctx context.Context) (bool, error) {
		return store.PriorityMembersOrderFill.Done(ctx, s.deps.Store.Pool)
	},
		"dispatch: read whether the priority_members order fill is finished; a priority's page sends the listing's text until a read answers")
}

func (s *server) readPriorities(ctx context.Context, projects []string, summary bool) (displaymodel.Priorities, int, error) {
	read, summarize := priorityReadQuery, prioritySummaryQuery
	switch {
	case !s.priorityMembersFilled(ctx):
		read, summarize = priorityReadWalkQuery, prioritySummaryWalkQuery
	case !s.priorityMembersFieldsFilled(ctx):
		read, summarize = priorityReadIssuesQuery, prioritySummaryIssuesQuery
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
	if err := s.deps.Store.Pool.SendBatch(ctx, priorityReadBatch(read, ids, projects, &answer)).Close(); err != nil {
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
