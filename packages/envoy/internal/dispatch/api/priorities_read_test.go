package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	bulkFaultProject = "BULK"
	bulkFaultRows    = 60
)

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

const (
	priorityMemberChildrenTerm = "member_children"
	priorityMemberIssueTerm    = "member_issue"
	priorityMemberIssueCTE     = "CTE " + priorityMemberIssueTerm
	priorityNewestEventCTE     = "CTE " + priorityNewestEventTerm
	priorityBacklogListCTE     = "CTE " + priorityBacklogListTerm
)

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

var priorityReadWalkQuery = `with recursive ` + priorityMemberTerms + `, ` + priorityMemberIssueTerm + ` as materialized (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at,
		       i.closed_at, i.last_seq, i.last_event_at, i.last_event_at_seq
		from (select distinct key collate "C" as key from members) m
		join issues i on i.key = m.key
		where ` + priorityProjectFilter + `
	), ` + priorityNewestEventTerms + `, unplaced as (
		select i.key, i.title, i.project_key, i.status, i.assignee, i.claimed_by, i.claimed_at, i.updated_at` + priorityUnplacedFrom + `
	), ` + priorityReadParts

var priorityUnplacedFrom = `
		from issues i
		where i.closed_at is null
			and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
			and ` + priorityProjectFilter + `
			and not exists (select 1 from members m where m.key = i.key)`

var priorityNewestEventTerms = priorityNewestEventTerm + ` as materialized (
		select member_issue.key,
		       case when member_issue.last_event_at_seq = member_issue.last_seq then member_issue.last_event_at
		            else (select last_seq_event.created_at
		                  from events last_seq_event
		                  where last_seq_event.issue_key = member_issue.key and last_seq_event.seq = member_issue.last_seq)
		       end as created_at
		from member_issue
		where member_issue.last_seq > 0
	)`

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

var prioritySummaryCounts = `
	select count(*) filter (where member_key.key is null),
	       (select count(distinct key) from backlog_origins)
	from issues i
	left join (select distinct key from members) member_key on member_key.key = i.key
	where i.closed_at is null
		and i.status in (` + store.QuoteLiterals(priorityInFlightStatuses) + `)
		and ` + priorityProjectFilter

var prioritySummaryWalkQuery = `with recursive ` + priorityMemberTerms + `, ` +
	priorityBacklogTerms(`members_seed s join issues i on i.key = s.key and `+priorityProjectFilter) + prioritySummaryCounts

func TestPrioritiesRead(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	for _, project := range []string{"CORE", "OPS", "WEB"} {
		createTestProject(t, handler, project)
	}
	written := []struct{ id, title, description, owner string }{
		{"ship-the-daemon", "Ship the daemon", "# Why\n\nThe daemon runs every workspace.", "alice"},
		{"cut-the-queue", "Cut the queue", "Nobody waits a day for a review.", "bob"},
		{"hold-the-line", "Hold the line", "The oldest work is finished first.", "alice"},
		{"keep-the-lights-on", "Keep the lights on", "The deployment answers every hour.", "bob"},
		{"pace-the-work", "Pace the work", "Work that waits says what it waits on.", "alice"},
		{"two-at-once", "Two at once", "Work may advance more than one priority.", "bob"},
	}
	ids := make([]string, 0, len(written))
	for _, priority := range written {
		ids = append(ids, createTestPriority(t, handler, map[string]any{
			"id": priority.id, "title": priority.title,
			"description": priority.description, "owner": priority.owner,
		}, "alice").ID)
	}

	coreRoot := seedPriorityIssue(t, handler, "CORE", "Daemon work", "in_progress", "", []string{"ship-the-daemon"})
	coreChild := seedPriorityIssue(t, handler, "CORE", "Daemon packaging", "todo", coreRoot, nil)
	seedPriorityIssue(t, handler, "OPS", "Runner work", "testing", "", []string{"ship-the-daemon"})
	webRoot := seedPriorityIssue(t, handler, "WEB", "Dashboard work", "needs_review", "", []string{"ship-the-daemon"})
	seedPriorityIssue(t, handler, "WEB", "Dashboard groundwork", "done", webRoot, nil)
	if claimed := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+coreRoot+"/claim",
		map[string]any{}, "alice"); claimed.Code != http.StatusOK {
		t.Fatalf("claim %s: status=%d body=%s", coreRoot, claimed.Code, claimed.Body.String())
	}
	if asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+coreChild+"/asks",
		map[string]any{"question": "Which packaging?"}, "alice"); asked.Code != http.StatusCreated {
		t.Fatalf("ask on %s: status=%d body=%s", coreChild, asked.Code, asked.Body.String())
	}

	queueRoot := seedPriorityIssue(t, handler, "CORE", "Queue work", "todo", "", []string{"cut-the-queue"})
	seedPriorityIssue(t, handler, "CORE", "Queue groundwork", "todo", queueRoot, nil)

	staleWork := seedPriorityIssue(t, handler, "CORE", "Old finished work", "done", "", []string{"hold-the-line"})
	recentWork := seedPriorityIssue(t, handler, "OPS", "Recent finished work", "done", "", []string{"keep-the-lights-on"})
	agedFrom := databaseNow(t, database.Pool).UTC()
	eightDaysAgo := agedFrom.Add(-8 * 24 * time.Hour)
	sixDaysAgo := agedFrom.Add(-6 * 24 * time.Hour)
	ageSeededIssue(t, database, staleWork, eightDaysAgo)
	ageSeededIssue(t, database, recentWork, sixDaysAgo)

	backlogOwn := seedPriorityIssue(t, handler, "CORE", "Backlog work", "todo", "", []string{"pace-the-work"})
	movedFrom := databaseNow(t, database.Pool)
	moveTestIssue(t, handler, backlogOwn, "backlog", "bob")
	inheritedOnly := seedPriorityIssue(t, handler, "CORE", "In backlog under its parent's priority alone", "todo", backlogOwn, nil)
	moveTestIssue(t, handler, inheritedOnly, "backlog", "bob")
	restated := seedPriorityIssue(t, handler, "CORE", "In backlog restating its parent's priority", "todo", backlogOwn, []string{"pace-the-work"})
	moveTestIssue(t, handler, restated, "backlog", "bob")

	bothParent := seedPriorityIssue(t, handler, "WEB", "Both arms' parent", "todo", "", []string{"pace-the-work"})
	bothArms := seedPriorityIssue(t, handler, "WEB", "Both arms", "todo", bothParent, []string{"two-at-once"})
	moveTestIssue(t, handler, bothArms, "backlog", "alice")

	unplaced := map[string]string{
		"in_progress":  seedPriorityIssue(t, handler, "CORE", "Unplaced work in progress", "in_progress", "", nil),
		"testing":      seedPriorityIssue(t, handler, "OPS", "Unplaced work in testing", "testing", "", nil),
		"needs_review": seedPriorityIssue(t, handler, "WEB", "Unplaced work in review", "needs_review", "", nil),
		"retro":        seedPriorityIssue(t, handler, "CORE", "Unplaced root in retro", "retro", "", nil),
	}
	seedPriorityIssue(t, handler, "CORE", "The child that carries the relation", "todo",
		unplaced["retro"], []string{"two-at-once"})

	bulkUnplaced, bulkBacklog := seedBulkFaults(t, database, "pace-the-work")

	body := readPriorities(t, handler, "")
	if body.Empty != "" {
		t.Fatalf("the body of a deployment holding six priorities says %q, want no such sentence", body.Empty)
	}
	if got := priorityIDsOf(body); !slices.Equal(got, ids) {
		t.Fatalf("the priorities are drawn %v, want the rank order %v", got, ids)
	}
	for index, priority := range written {
		row := body.Priorities[index]
		if row.Description != priority.description || row.Owner != priority.owner {
			t.Fatalf("%s is drawn with description %q and owner %q, want %q and %q",
				row.ID, row.Description, row.Owner, priority.description, priority.owner)
		}
	}

	ship := priorityRow(t, body, "ship-the-daemon")
	assertStatusCounts(t, ship, map[string]int{"in_progress": 1, "todo": 1, "testing": 1, "needs_review": 1})
	if ship.Work.Claimed != 1 || ship.Work.OpenAsks != 1 || ship.Work.ClosedLast7Days != 1 {
		t.Fatalf("ship-the-daemon's work = claimed %d, open asks %d, closed in seven days %d, want 1, 1 and 1",
			ship.Work.Claimed, ship.Work.OpenAsks, ship.Work.ClosedLast7Days)
	}
	if ship.Work.NewestEventAt == nil {
		t.Fatal("ship-the-daemon carries no newest event, want the newest event on an issue that advances it")
	}

	beforeComment := *ship.Work.NewestEventAt
	if commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+coreChild+"/comments",
		map[string]any{"body": "The packaging is ready."}, "bob"); commented.Code != http.StatusCreated {
		t.Fatalf("comment on %s: status=%d body=%s", coreChild, commented.Code, commented.Body.String())
	}
	afterComment := priorityRow(t, readPriorities(t, handler, ""), "ship-the-daemon").Work.NewestEventAt
	if afterComment == nil || !afterComment.After(beforeComment) {
		t.Fatalf("the newest event under ship-the-daemon is %v after a comment on %s, want it past %v",
			afterComment, coreChild, beforeComment)
	}

	assertStatusCounts(t, priorityRow(t, body, "cut-the-queue"), map[string]int{"todo": 2})

	stale := priorityRow(t, body, "hold-the-line")
	if stale.Work.ClosedLast7Days != 0 {
		t.Fatalf("hold-the-line counts %d issues closed in the last seven days, want none: its work closed eight days ago",
			stale.Work.ClosedLast7Days)
	}
	assertNewestEvent(t, stale, eightDaysAgo)
	recent := priorityRow(t, body, "keep-the-lights-on")
	if recent.Work.ClosedLast7Days != 1 {
		t.Fatalf("keep-the-lights-on counts %d issues closed in the last seven days, want the one closed six days ago",
			recent.Work.ClosedLast7Days)
	}
	assertNewestEvent(t, recent, sixDaysAgo)

	wantUnplaced := len(unplaced) + bulkFaultRows
	if body.WorkUnderNoPriority.Count != wantUnplaced {
		t.Fatalf("the work in flight under no priority = %d, want %d", body.WorkUnderNoPriority.Count, wantUnplaced)
	}
	if got := body.WorkUnderNoPriority.ByProject; got["CORE"] != 2 || got["OPS"] != 1 ||
		got["WEB"] != 1 || got[bulkFaultProject] != bulkFaultRows {
		t.Fatalf("the work in flight under no priority by project = %v, want CORE 2, OPS 1, WEB 1 and %s %d",
			got, bulkFaultProject, bulkFaultRows)
	}
	if len(body.WorkUnderNoPriority.Issues) != priorityFaultRows {
		t.Fatalf("the work in flight under no priority draws %d rows, want %d",
			len(body.WorkUnderNoPriority.Issues), priorityFaultRows)
	}
	drawn := map[string]model.PriorityIssue{}
	for _, issue := range body.WorkUnderNoPriority.Issues {
		drawn[issue.Key] = issue
		if issue.Advances == nil || len(issue.Advances) != 0 {
			t.Fatalf("%s is listed as work under no priority and advances %v, want the empty list",
				issue.Key, advanceEntries(issue.Advances))
		}
	}
	for status, key := range unplaced {
		row, listed := drawn[key]
		if !listed {
			t.Fatalf("the work in flight under no priority does not draw %s, which stands in %s", key, status)
		}
		if row.Status != status {
			t.Fatalf("the work in flight under no priority draws %s in %q, want %s", key, row.Status, status)
		}
	}

	notFaulted := map[string]string{
		inheritedOnly: "it names no priority itself",
		restated:      "the issue above it carries the priority it names",
	}
	for key, why := range notFaulted {
		if slices.Contains(faultKeys(body.PriorityWorkParked.Issues), key) {
			t.Fatalf("the priority work in backlog or icebox lists %s, want it left out: %s", key, why)
		}
	}
	wantBacklog := 2 + bulkFaultRows
	if body.PriorityWorkParked.Count != wantBacklog {
		t.Fatalf("the priority work in backlog or icebox = %d, want %d", body.PriorityWorkParked.Count, wantBacklog)
	}
	if len(body.PriorityWorkParked.Issues) != priorityFaultRows {
		t.Fatalf("the priority work in backlog or icebox draws %d rows, want %d",
			len(body.PriorityWorkParked.Issues), priorityFaultRows)
	}
	own := backlogRow(t, body, backlogOwn)
	if got := advanceEntries(own.Advances); own.Status != "backlog" ||
		!slices.Equal(got, []string{"pace-the-work own"}) {
		t.Fatalf("%s stands in %q advancing %v, want backlog under pace-the-work, which it states itself",
			backlogOwn, own.Status, got)
	}
	if own.MovedAt == nil || own.MovedBy == nil || *own.MovedBy != (model.Actor{Kind: "user", ID: "bob", Proven: true}) {
		t.Fatalf("%s was moved at %v by %v, want the moment and the person the events record",
			backlogOwn, own.MovedAt, own.MovedBy)
	}
	if movedBy := databaseNow(t, database.Pool); own.MovedAt.Before(movedFrom) || own.MovedAt.After(movedBy) {
		t.Fatalf("%s says it was moved at %v, want the moment of the write this test made, between %v and %v on the database's clock",
			backlogOwn, own.MovedAt, movedFrom, movedBy)
	}
	assertNoReason(t, handler)

	together := backlogRow(t, body, bothArms)
	if got := advanceEntries(together.Advances); !slices.Equal(got, []string{"pace-the-work inherited", "two-at-once own"}) {
		t.Fatalf("%s stands in backlog under %v, want the priority it inherits and the one it states, each marked",
			bothArms, got)
	}
	if got := body.PriorityWorkParked.ByPriority; len(got) != 2 || got["two-at-once"] != 1 || got["pace-the-work"] != 1+bulkFaultRows {
		t.Fatalf("the work in backlog or icebox by priority = %v, want two-at-once 1 and pace-the-work %d",
			got, 1+bulkFaultRows)
	}
	if got := priorityRow(t, body, "pace-the-work").Work.ByStatus["backlog"]; got != 4+bulkFaultRows {
		t.Fatalf("pace-the-work counts %d issues in backlog, want %d: the parent, its two children, the issue of both arms and the bulk rows",
			got, 4+bulkFaultRows)
	}

	listedBacklog := listedIssueKeys(t, handler, backlogTabListing)
	for key, why := range notFaulted {
		if slices.Contains(listedBacklog, key) {
			t.Fatalf("%s answers %s, want it left out: %s", backlogTabListing, key, why)
		}
	}
	if len(listedBacklog) != wantBacklog {
		t.Fatalf("%s answers %d issues, want the read's %d", backlogTabListing, len(listedBacklog), wantBacklog)
	}
	scoped := "/api/v1/issues?advances=pace-the-work&open=true"
	scopedKeys := listedIssueKeys(t, handler, scoped)
	for key := range notFaulted {
		if !slices.Contains(scopedKeys, key) {
			t.Fatalf("%s answers %v, want %s among them: it advances pace-the-work", scoped, scopedKeys, key)
		}
	}

	bulk := readPriorities(t, handler, "project="+bulkFaultProject)
	if bulk.WorkUnderNoPriority.Count != bulkFaultRows || len(bulk.WorkUnderNoPriority.Issues) != priorityFaultRows {
		t.Fatalf("the bulk project's work under no priority = %d issues drawn %d, want %d drawn %d",
			bulk.WorkUnderNoPriority.Count, len(bulk.WorkUnderNoPriority.Issues), bulkFaultRows, priorityFaultRows)
	}
	if got := faultKeys(bulk.WorkUnderNoPriority.Issues); !slices.Equal(got, bulkUnplaced[:priorityFaultRows]) {
		t.Fatalf("the bulk project's work under no priority is drawn %v, want the newest %d by the time each issue changed: %v",
			got, priorityFaultRows, bulkUnplaced[:priorityFaultRows])
	}
	if bulk.PriorityWorkParked.Count != bulkFaultRows || len(bulk.PriorityWorkParked.Issues) != priorityFaultRows {
		t.Fatalf("the bulk project's work in backlog or icebox = %d issues drawn %d, want %d drawn %d",
			bulk.PriorityWorkParked.Count, len(bulk.PriorityWorkParked.Issues), bulkFaultRows, priorityFaultRows)
	}
	if got := faultKeys(bulk.PriorityWorkParked.Issues); !slices.Equal(got, bulkBacklog[:priorityFaultRows]) {
		t.Fatalf("the bulk project's work in backlog or icebox is drawn %v, want the newest %d by the time each was moved: %v",
			got, priorityFaultRows, bulkBacklog[:priorityFaultRows])
	}

	narrowed := readPriorities(t, handler, "project=CORE")
	if got := priorityIDsOf(narrowed); !slices.Equal(got, ids) {
		t.Fatalf("the narrowed read draws the priorities %v, want all six: a priority belongs to no project", got)
	}
	assertStatusCounts(t, priorityRow(t, narrowed, "ship-the-daemon"), map[string]int{"in_progress": 1, "todo": 1})
	if row := priorityRow(t, narrowed, "ship-the-daemon"); row.Work.Claimed != 1 || row.Work.ClosedLast7Days != 0 {
		t.Fatalf("ship-the-daemon narrowed to CORE = claimed %d, closed in seven days %d, want 1 and 0",
			row.Work.Claimed, row.Work.ClosedLast7Days)
	}
	if narrowed.WorkUnderNoPriority.Count != 2 || len(narrowed.WorkUnderNoPriority.ByProject) != 1 {
		t.Fatalf("the work under no priority narrowed to CORE = %d by %v, want the two of that project alone",
			narrowed.WorkUnderNoPriority.Count, narrowed.WorkUnderNoPriority.ByProject)
	}
	if got := faultKeys(narrowed.PriorityWorkParked.Issues); narrowed.PriorityWorkParked.Count != 1 ||
		!slices.Equal(got, []string{backlogOwn}) {
		t.Fatalf("the work in backlog or icebox narrowed to CORE = %d rows %v, want %s alone",
			narrowed.PriorityWorkParked.Count, got, backlogOwn)
	}

	summary := readPriorities(t, handler, "summary=true")
	if len(summary.Priorities) != 0 {
		t.Fatalf("the summary draws %d priorities, want none", len(summary.Priorities))
	}
	if summary.WorkUnderNoPriority.Count != wantUnplaced || summary.PriorityWorkParked.Count != wantBacklog {
		t.Fatalf("the summary counts %d and %d, want the whole read's %d and %d",
			summary.WorkUnderNoPriority.Count, summary.PriorityWorkParked.Count, wantUnplaced, wantBacklog)
	}
	if len(summary.WorkUnderNoPriority.Issues) != 0 || len(summary.PriorityWorkParked.Issues) != 0 {
		t.Fatalf("the summary draws %d and %d rows, want none of either",
			len(summary.WorkUnderNoPriority.Issues), len(summary.PriorityWorkParked.Issues))
	}
	if len(summary.WorkUnderNoPriority.ByProject) != 0 || len(summary.PriorityWorkParked.ByPriority) != 0 {
		t.Fatalf("the summary groups %v and %v, want neither grouping",
			summary.WorkUnderNoPriority.ByProject, summary.PriorityWorkParked.ByPriority)
	}

	for _, read := range []struct {
		query    string
		projects []string
		summary  bool
	}{
		{"", []string{}, false},
		{"project=" + bulkFaultProject, []string{bulkFaultProject}, false},
		{"project=CORE", []string{"CORE"}, false},
		{"summary=true", []string{}, true},
	} {
		walked := walkedPrioritiesBytes(t, database, read.projects, read.summary)
		if got := readPrioritiesBytes(t, handler, read.query); !bytes.Equal(got, walked) {
			t.Errorf("GET /api/v1/priorities?%s over the stored membership answers %d bytes, want the walk's %d byte for byte:\n%.600s\nwant\n%.600s",
				read.query, len(got), len(walked), got, walked)
		}
	}

	empty, _ := newTestHandlerWithStore(t)
	emptyBody := readPriorities(t, empty, "")
	if len(emptyBody.Priorities) != 0 || emptyBody.Empty != priorityNoneWritten {
		t.Fatalf("the body of a deployment with no priority = %d priorities, empty %q, want none and %q",
			len(emptyBody.Priorities), emptyBody.Empty, priorityNoneWritten)
	}
	if emptyBody.WorkUnderNoPriority.Count != 0 || emptyBody.PriorityWorkParked.Count != 0 {
		t.Fatalf("the body of a deployment with no priority counts %d and %d faults, want none of either",
			emptyBody.WorkUnderNoPriority.Count, emptyBody.PriorityWorkParked.Count)
	}
}

func TestThePrioritiesReadCountsWorkWhenNoPriorityIsLive(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "CORE")
	createTestPriority(t, handler, map[string]any{
		"id": "only-goal", "title": "Only goal", "description": "The one priority.", "owner": "alice",
	}, "alice")
	issue := seedPriorityIssue(t, handler, "CORE", "Work under the only goal", "in_progress", "", []string{"only-goal"})
	if deleted := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/priorities/only-goal", nil, "alice"); deleted.Code != http.StatusNoContent {
		t.Fatalf("delete only-goal: status=%d body=%s", deleted.Code, deleted.Body.String())
	}

	full := readPriorities(t, handler, "")
	if len(full.Priorities) != 0 {
		t.Fatalf("the read draws %v, want no priority once the only one is deleted", priorityIDsOf(full))
	}
	if full.WorkUnderNoPriority.Count != 1 {
		t.Fatalf("the work in flight under no priority = %d, want 1", full.WorkUnderNoPriority.Count)
	}
	if got := faultKeys(full.WorkUnderNoPriority.Issues); !slices.Equal(got, []string{issue}) {
		t.Fatalf("the work under no priority lists %v, want [%s]", got, issue)
	}

	summary := readPriorities(t, handler, "summary=true")
	if summary.WorkUnderNoPriority.Count != 1 {
		t.Fatalf("the summary counts %d issues in flight under no priority, want 1", summary.WorkUnderNoPriority.Count)
	}
}

func readPriorities(t *testing.T, handler http.Handler, query string) displaymodel.Priorities {
	t.Helper()
	return decodeBody[displaymodel.Priorities](t, readPrioritiesResponse(t, handler, query))
}

func readPrioritiesBytes(t *testing.T, handler http.Handler, query string) []byte {
	t.Helper()
	return readPrioritiesResponse(t, handler, query).Body.Bytes()
}

func walkedPrioritiesBytes(t *testing.T, database *store.Store, projects []string, summary bool) []byte {
	t.Helper()
	ctx := context.Background()
	nodes, err := prioritystore.List(ctx, database.Pool)
	if err != nil {
		t.Fatalf("list the live priorities: %v", err)
	}
	body := displaymodel.Priorities{
		Priorities:          []displaymodel.PriorityRow{},
		WorkUnderNoPriority: model.WorkUnderNoPriority{ByProject: map[string]int{}, Issues: []model.PriorityIssue{}},
		PriorityWorkParked:  model.PriorityWorkParked{ByPriority: map[string]int{}, Issues: []model.PriorityIssue{}},
	}
	ids, at := make([]string, len(nodes)), make(map[string]int, len(nodes))
	for index, node := range nodes {
		ids[index], at[node.ID] = node.ID, index
	}
	if summary {
		if err := database.Pool.QueryRow(ctx, prioritySummaryWalkQuery, ids, projects).
			Scan(&body.WorkUnderNoPriority.Count, &body.PriorityWorkParked.Count); err != nil {
			t.Fatalf("count the faults by the walk: %v", err)
		}
	} else {
		var answer priorityReadAnswer
		if err := database.Pool.SendBatch(ctx, priorityReadBatch(priorityReadWalkQuery, ids, projects, &answer)).Close(); err != nil {
			t.Fatalf("read the priorities by the walk: %v", err)
		}
		for _, node := range nodes {
			body.Priorities = append(body.Priorities, displaymodel.PriorityRow{
				Priority: priorityFrom(node), Work: model.PriorityWork{ByStatus: zeroPriorityStatusCounts()},
			})
		}
		answer.fill(&body, at)
	}
	response := httptest.NewRecorder()
	WriteJSON(response, http.StatusOK, body)
	return response.Body.Bytes()
}

func readPrioritiesResponse(t *testing.T, handler http.Handler, query string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/priorities"
	if query != "" {
		target += "?" + query
	}
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return response
}

func priorityIDsOf(body displaymodel.Priorities) []string {
	ids := make([]string, 0, len(body.Priorities))
	for _, row := range body.Priorities {
		ids = append(ids, row.ID)
	}
	return ids
}

func priorityRow(t *testing.T, body displaymodel.Priorities, id string) displaymodel.PriorityRow {
	t.Helper()
	for _, row := range body.Priorities {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("the body draws no priority %q: %v", id, priorityIDsOf(body))
	return displaymodel.PriorityRow{}
}

func backlogRow(t *testing.T, body displaymodel.Priorities, key string) model.PriorityIssue {
	t.Helper()
	for _, issue := range body.PriorityWorkParked.Issues {
		if issue.Key == key {
			return issue
		}
	}
	t.Fatalf("the work in backlog or icebox draws no row for %s: %v", key, faultKeys(body.PriorityWorkParked.Issues))
	return model.PriorityIssue{}
}

func faultKeys(issues []model.PriorityIssue) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	return keys
}

func assertStatusCounts(t *testing.T, row displaymodel.PriorityRow, want map[string]int) {
	t.Helper()
	if len(row.Work.ByStatus) != len(model.IssueStatuses) {
		t.Fatalf("%s counts %d statuses, want every status of the lifecycle: %v",
			row.ID, len(row.Work.ByStatus), row.Work.ByStatus)
	}
	for _, status := range model.IssueStatuses {
		if got := row.Work.ByStatus[status]; got != want[status] {
			t.Fatalf("%s counts %d issues in %s, want %d (%v)", row.ID, got, status, want[status], row.Work.ByStatus)
		}
	}
}

func assertNewestEvent(t *testing.T, row displaymodel.PriorityRow, want time.Time) {
	t.Helper()
	if row.Work.NewestEventAt == nil {
		t.Fatalf("%s carries no newest event, want one at %v", row.ID, want)
	}
	if row.Work.NewestEventAt.Sub(want).Abs() > time.Minute {
		t.Fatalf("%s's newest event is %v, want the %v its members' events carry",
			row.ID, row.Work.NewestEventAt, want)
	}
}

func assertNoReason(t *testing.T, handler http.Handler) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the priorities: status=%d body=%s", response.Code, response.Body.String())
	}
	var body struct {
		PriorityWorkParked struct {
			Issues []map[string]json.RawMessage `json:"issues"`
		} `json:"priority_work_parked"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the priorities: %v", err)
	}
	if len(body.PriorityWorkParked.Issues) == 0 {
		t.Fatal("the parked work draws no row; a reading of its fields proves nothing")
	}
	for _, issue := range body.PriorityWorkParked.Issues {
		for field := range issue {
			if field == "reason" {
				t.Fatalf("a parked row carries a reason: %v", issue)
			}
			if field == "priorities" {
				t.Fatalf("a parked row carries a bare priorities list: %v", issue)
			}
		}
		for _, field := range []string{"moved_at", "moved_by", "advances", "changed_at"} {
			if _, carried := issue[field]; !carried {
				t.Fatalf("a parked row carries no %s: %v", field, issue)
			}
		}
	}
}

func mustPriorityWrite(t *testing.T, handler http.Handler, method, path string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, method, path, body, "alice")
	if response.Code != want {
		t.Fatalf("%s %s: status=%d body=%.1000s, want %d", method, path, response.Code, response.Body.String(), want)
	}
	return response
}

func seedPriorityIssue(t *testing.T, handler http.Handler, project, title, status, parent string, advances []string) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	if len(advances) > 0 {
		body["advances"] = advances
	}
	key := createAdvancingIssue(t, handler, body, "alice").Key
	if status != "" {
		moveTestIssue(t, handler, key, status, "alice")
	}
	return key
}

func moveTestIssue(t *testing.T, handler http.Handler, key, status, login string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]any{"status": status}, login)
	if response.Code != http.StatusOK {
		t.Fatalf("move %s to %s: status=%d body=%s", key, status, response.Code, response.Body.String())
	}
}

func ageSeededIssue(t *testing.T, database *store.Store, key string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		update issues
		set created_at = $2::timestamptz, updated_at = $2::timestamptz,
		    closed_at = case when closed_at is null then null else $2::timestamptz end,
		    last_event_at = case when last_event_at is null then null else $2::timestamptz end
		where key = $1
	`, key, at); err != nil {
		t.Fatalf("age %s: %v", key, err)
	}
	if _, err := database.Pool.Exec(ctx, `update events set created_at = $2 where issue_key = $1`, key, at); err != nil {
		t.Fatalf("age %s's events: %v", key, err)
	}
}

func seedBulkFaults(t *testing.T, database *store.Store, priority string) (unplaced, parked []string) {
	t.Helper()
	base := databaseNow(t, database.Pool).UTC().Add(-time.Hour)
	inFlight := priorityInFlightStatuses
	issues := make([][]any, 0, 2*bulkFaultRows)
	events := make([][]any, 0, bulkFaultRows)
	tuples := make([][]any, 0, bulkFaultRows)
	moved := seededIssuePayload(t, "backlog", "status")
	for index := range bulkFaultRows {
		at := base.Add(-time.Duration(index) * time.Minute)
		unplacedKey := seededIssueKey(bulkFaultProject, index+1)
		issues = append(issues, seededIssueRow{
			key: unplacedKey, project: bulkFaultProject, number: index + 1,
			title:  fmt.Sprintf("Bulk work in flight %02d", index),
			status: inFlight[index%len(inFlight)], rank: seededRank(index), at: at,
		}.values())
		unplaced = append(unplaced, unplacedKey)

		parkedKey := seededIssueKey(bulkFaultProject, bulkFaultRows+index+1)
		issues = append(issues, seededIssueRow{
			key: parkedKey, project: bulkFaultProject, number: bulkFaultRows + index + 1,
			title: fmt.Sprintf("Bulk parked work %02d", index), status: "backlog",
			rank: seededRank(bulkFaultRows + index), at: at, lastSeq: 1,
		}.values())
		events = append(events, seededEvent(parkedKey, 1, "issue.updated", moved, at))
		tuples = append(tuples, seededAdvancesTuple(parkedKey, priority, at))
		parked = append(parked, parkedKey)
	}
	copySeededRows(t, database, "projects", seededProjectColumns,
		[][]any{seededProject(bulkFaultProject, 2*bulkFaultRows, base)})
	copySeededRows(t, database, "issues", seededIssueColumns, issues)
	copySeededRows(t, database, "events", seededEventColumns, events)
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, tuples)
	return unplaced, parked
}
