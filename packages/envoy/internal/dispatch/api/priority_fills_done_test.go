package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const limitedPriorityMember = "limited-priority@example.com"

var priorityFillMarkerNames = []string{
	"priority_members_fill",
	"priority_members_fields_fill",
	"priority_members_order_fill",
	"issue_resolved_fill",
}

type priorityMarkerState struct {
	present bool
	cursor  string
	done    bool
}

type closedPriorityMarkerRig struct {
	rig            *privateProjectRig
	priority       displaymodel.Priority
	hidden         string
	visible        string
	visiblePeer    string
	fallbackCursor string
	basePageTarget string
}

func newClosedPriorityMarkerRig(t *testing.T, ctx context.Context) *closedPriorityMarkerRig {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")

	priority := createTestPriority(t, rig.handler, map[string]any{
		"id": "closed-marker-priority", "title": "Closed marker priority", "owner": brokerTestPerson,
	}, brokerTestPerson)
	hidden := rig.issue(t, privateTestProject, "Private priority source", map[string]any{
		"priority": 1, "advances": []string{priority.ID},
	})
	visible := rig.issue(t, brokerTestProject, "Visible priority work", map[string]any{
		"parent": hidden, "advances": []string{priority.ID},
	})
	visiblePeer := rig.issue(t, brokerTestProject, "Second visible priority work", map[string]any{
		"parent": hidden, "advances": []string{priority.ID},
	})
	fillPriorityMembers(t, rig.database)
	fillIssueResolved(t, rig.database)

	for _, name := range priorityFillMarkerNames {
		table := pgx.Identifier{"public", name}.Sanitize()
		for _, statement := range []string{
			`alter table only ` + table + ` enable row level security`,
			`drop policy if exists dispatch_row_security on ` + table,
			`create policy dispatch_row_security on ` + table + ` to dispatch_app using (false) with check (false)`,
			`revoke select, insert, update, delete on ` + table + ` from dispatch_app`,
			`drop policy if exists dispatch_other_roles on ` + table,
			`create policy dispatch_other_roles on ` + table + ` using (not (select public.dispatch_request_role()))`,
		} {
			if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}

	return &closedPriorityMarkerRig{
		rig:         rig,
		priority:    priority,
		hidden:      hidden,
		visible:     visible,
		visiblePeer: visiblePeer,
		fallbackCursor: priorityPageCursorOf(displaymodel.IssueSummary{
			Key: visible, Status: model.IssueStatuses[0], Rank: "U", CreatedAt: time.Now().UTC(),
		}),
		basePageTarget: "/api/v1/issues?advances=" + priority.ID + "&limit=1",
	}
}

func (f *closedPriorityMarkerRig) assertMarkersDenyAllVerbs(t *testing.T, ctx context.Context, login string) {
	t.Helper()
	// Wrap deliberate closed-table negative probes so the package request-index check judges real route SQL only.
	viewerCtx := withRequestViewer(f.rig.served.requestContext(ctx), model.BrowserActor(login))
	probeCtx, _ := storetest.WithOwnRequestStatements(viewerCtx)
	for _, name := range priorityFillMarkerNames {
		table := pgx.Identifier{"public", name}.Sanitize()
		for _, verb := range []struct {
			name string
			sql  string
		}{
			{"SELECT", `select done, cursor from ` + table},
			{"INSERT", `insert into ` + table + ` (singleton, migration_xid) values (true, '0'::xid8)`},
			{"UPDATE", `update ` + table + ` set done = false`},
			{"DELETE", `delete from ` + table},
		} {
			_, err := f.rig.served.deps.Store.Pool.Exec(probeCtx, verb.sql)
			if !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatalf("%s direct request %s on %s returned %v, want SQLSTATE 42501", login, verb.name, name, err)
			}
		}
	}
}

func (f *closedPriorityMarkerRig) resetCaches() {
	for _, cache := range []*fillRecordRead{
		&f.rig.served.priorityMembers,
		&f.rig.served.priorityMembersFields,
		&f.rig.served.priorityMembersOrder,
		&f.rig.served.issueResolved,
	} {
		cache.filled.Store(false)
		cache.rereadAt.Store(0)
	}
}

func (f *closedPriorityMarkerRig) setMarkers(t *testing.T, ctx context.Context, members, fields, order, resolved priorityMarkerState) {
	t.Helper()
	for _, item := range []struct {
		table string
		state priorityMarkerState
	}{
		{"priority_members_fill", members},
		{"priority_members_fields_fill", fields},
		{"priority_members_order_fill", order},
		{"issue_resolved_fill", resolved},
	} {
		table := pgx.Identifier{"public", item.table}.Sanitize()
		if _, err := f.rig.database.Pool.Exec(ctx, `delete from `+table); err != nil {
			t.Fatalf("clear %s: %v", item.table, err)
		}
		if !item.state.present {
			continue
		}
		if _, err := f.rig.database.Pool.Exec(ctx, `
			insert into `+table+` (singleton, cursor, migration_xid, done, completed_at)
			values (true, $1, '0'::xid8, $2, case when $2 then now() end)
		`, item.state.cursor, item.state.done); err != nil {
			t.Fatalf("seed %s: %v", item.table, err)
		}
	}
	f.resetCaches()
}

func (f *closedPriorityMarkerRig) assertPrioritiesTotal(t *testing.T, login string, wantTotal int, forbidHidden bool) {
	t.Helper()
	response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/priorities", nil, login)
	requireTaken(t, "read priorities through closed markers", response, http.StatusOK)
	if strings.Contains(response.Body.String(), "SECRET-CURSOR") {
		t.Errorf("priorities response leaked marker cursor: %s", response.Body)
	}
	if forbidHidden && strings.Contains(response.Body.String(), f.hidden) {
		t.Errorf("priorities response disclosed hidden issue %s: %s", f.hidden, response.Body)
	}
	body := decodeBody[displaymodel.Priorities](t, response)
	row := priorityRow(t, body, f.priority.ID)
	total := 0
	for _, count := range row.Work.ByStatus {
		total += count
	}
	if total != wantTotal {
		t.Errorf("priority %s by_status total = %d (%v), want %d", f.priority.ID, total, row.Work.ByStatus, wantTotal)
	}
}

func (f *closedPriorityMarkerRig) assertPagedListingAndCursor(
	t *testing.T,
	get func(path string) *httptest.ResponseRecorder,
	wantKeys []string,
	wantSource bool,
	wantPageServed bool,
	forbidHidden bool,
) {
	t.Helper()
	wantSorted := slices.Clone(wantKeys)
	slices.Sort(wantSorted)
	wantTotal := len(wantSorted)

	checkRow := func(row displaymodel.IssueSummary) {
		t.Helper()
		if row.ResolvedPriority == nil || *row.ResolvedPriority != 1 {
			t.Errorf("issue %s resolved_priority = %v, want 1", row.Key, row.ResolvedPriority)
		}
		if row.Key == f.visible || row.Key == f.visiblePeer {
			if wantSource {
				if row.PriorityFrom == nil || *row.PriorityFrom != f.hidden {
					t.Errorf("issue %s priority_from = %v, want %s", row.Key, row.PriorityFrom, f.hidden)
				}
			} else if row.PriorityFrom != nil || row.Parent != nil {
				t.Errorf("issue %s disclosed hidden ancestry: priority_from=%v parent=%v", row.Key, row.PriorityFrom, row.Parent)
			}
		}
	}

	var offsetKeys []string
	var firstNextAfter string
	for offset := range wantTotal {
		response := get(fmt.Sprintf("%s&offset=%d", f.basePageTarget, offset))
		requireTaken(t, fmt.Sprintf("paged listing offset=%d", offset), response, http.StatusOK)
		if strings.Contains(response.Body.String(), "SECRET-CURSOR") {
			t.Errorf("paged listing leaked marker cursor: %s", response.Body)
		}
		if forbidHidden && strings.Contains(response.Body.String(), f.hidden) {
			t.Errorf("paged listing disclosed hidden issue %s: %s", f.hidden, response.Body)
		}
		got := decodeBody[displaymodel.IssueSummaryPage](t, response)
		if got.Total != wantTotal || len(got.Issues) != 1 {
			t.Fatalf("offset=%d answered total=%d len=%d, want total=%d len=1: %s",
				offset, got.Total, len(got.Issues), wantTotal, response.Body)
		}
		if offset == 0 {
			firstNextAfter = got.NextAfter
		}
		checkRow(got.Issues[0])
		offsetKeys = append(offsetKeys, got.Issues[0].Key)
	}
	slices.Sort(offsetKeys)
	if !slices.Equal(offsetKeys, wantSorted) {
		t.Errorf("offset pagination keys = %v, want %v", offsetKeys, wantSorted)
	}

	if !wantPageServed {
		if firstNextAfter != "" {
			t.Errorf("unserved priority page emitted next_after = %q, want empty", firstNextAfter)
		}
		refused := get(f.basePageTarget + "&after=" + url.QueryEscape(f.fallbackCursor))
		body := decodeBody[refusalAnswer](t, refused)
		if refused.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" || !strings.Contains(body.Error, priorityPageAfterUnserved) {
			t.Errorf("after while unserved = %d %s, want 400 INVALID_QUERY %q", refused.Code, refused.Body, priorityPageAfterUnserved)
		}
		return
	}

	if firstNextAfter == "" {
		t.Fatalf("served priority page at offset=0 omitted next_after (total=%d)", wantTotal)
	}
	var cursorKeys []string
	first := get(f.basePageTarget + "&offset=0")
	requireTaken(t, "cursor walk opening page", first, http.StatusOK)
	page := decodeBody[displaymodel.IssueSummaryPage](t, first)
	cursorKeys = append(cursorKeys, page.Issues[0].Key)
	after := page.NextAfter
	for step := 1; step < wantTotal; step++ {
		if after == "" {
			t.Fatalf("cursor walk ended early at step %d of %d", step, wantTotal)
		}
		response := get(f.basePageTarget + "&after=" + url.QueryEscape(after))
		requireTaken(t, fmt.Sprintf("cursor walk step %d", step), response, http.StatusOK)
		if strings.Contains(response.Body.String(), "SECRET-CURSOR") {
			t.Errorf("cursor walk leaked marker cursor: %s", response.Body)
		}
		if forbidHidden && strings.Contains(response.Body.String(), f.hidden) {
			t.Errorf("cursor walk disclosed hidden issue %s: %s", f.hidden, response.Body)
		}
		next := decodeBody[displaymodel.IssueSummaryPage](t, response)
		if next.Total != wantTotal || len(next.Issues) != 1 {
			t.Fatalf("cursor step %d answered total=%d len=%d, want total=%d len=1: %s",
				step, next.Total, len(next.Issues), wantTotal, response.Body)
		}
		checkRow(next.Issues[0])
		cursorKeys = append(cursorKeys, next.Issues[0].Key)
		after = next.NextAfter
	}
	if after != "" {
		t.Errorf("cursor walk still returned next_after = %q after final issue", after)
	}
	slices.Sort(cursorKeys)
	if !slices.Equal(cursorKeys, wantSorted) {
		t.Errorf("cursor pagination keys = %v, want %v", cursorKeys, wantSorted)
	}
}

func TestPriorityConsumersReadClosedFillMarkersPublicViewer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newClosedPriorityMarkerRig(t, ctx)
	fixture.assertMarkersDenyAllVerbs(t, ctx, brokerTestPerson)

	viewerCtx := withRequestViewer(fixture.rig.served.requestContext(ctx), model.BrowserActor(brokerTestPerson))
	cases := []struct {
		name                             string
		members, fields, order, resolved priorityMarkerState
		wantListingSource                issueListingSource
		wantPageSource                   issueListingSource
		wantPageServed                   bool
	}{
		{
			name:              "not-started",
			members:           priorityMarkerState{present: true},
			fields:            priorityMarkerState{present: true},
			order:             priorityMarkerState{present: true},
			resolved:          priorityMarkerState{present: true},
			wantListingSource: listingWalk,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "in-progress",
			members:           priorityMarkerState{present: true, cursor: "SECRET-CURSOR-1"},
			fields:            priorityMarkerState{present: true, cursor: "SECRET-CURSOR-2"},
			order:             priorityMarkerState{present: true, cursor: "SECRET-CURSOR-3"},
			resolved:          priorityMarkerState{present: true, cursor: "SECRET-CURSOR-4"},
			wantListingSource: listingWalk,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "members done only",
			members:           priorityMarkerState{present: true, cursor: "SECRET-CURSOR-1", done: true},
			fields:            priorityMarkerState{present: true, cursor: "SECRET-CURSOR-2"},
			order:             priorityMarkerState{present: true, cursor: "SECRET-CURSOR-3"},
			resolved:          priorityMarkerState{present: true, cursor: "SECRET-CURSOR-4"},
			wantListingSource: listingStored,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "members and resolved done",
			members:           priorityMarkerState{present: true, cursor: "SECRET-CURSOR-1", done: true},
			fields:            priorityMarkerState{present: true, cursor: "SECRET-CURSOR-2"},
			order:             priorityMarkerState{present: true, cursor: "SECRET-CURSOR-3"},
			resolved:          priorityMarkerState{present: true, cursor: "SECRET-CURSOR-4", done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "members, resolved and fields done",
			members:           priorityMarkerState{present: true, cursor: "SECRET-CURSOR-1", done: true},
			fields:            priorityMarkerState{present: true, cursor: "SECRET-CURSOR-2", done: true},
			order:             priorityMarkerState{present: true, cursor: "SECRET-CURSOR-3"},
			resolved:          priorityMarkerState{present: true, cursor: "SECRET-CURSOR-4", done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "all four completed",
			members:           priorityMarkerState{present: true, cursor: "SECRET-CURSOR-1", done: true},
			fields:            priorityMarkerState{present: true, cursor: "SECRET-CURSOR-2", done: true},
			order:             priorityMarkerState{present: true, cursor: "SECRET-CURSOR-3", done: true},
			resolved:          priorityMarkerState{present: true, cursor: "SECRET-CURSOR-4", done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingResolved,
			wantPageServed:    true,
		},
		{
			name:              "missing order marker falls back to listing page only",
			members:           priorityMarkerState{present: true, done: true},
			fields:            priorityMarkerState{present: true, done: true},
			order:             priorityMarkerState{present: false},
			resolved:          priorityMarkerState{present: true, done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "missing fields marker falls back to unserved page",
			members:           priorityMarkerState{present: true, done: true},
			fields:            priorityMarkerState{present: false},
			order:             priorityMarkerState{present: true, done: true},
			resolved:          priorityMarkerState{present: true, done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "missing issue_resolved marker falls back to listingStored",
			members:           priorityMarkerState{present: true, done: true},
			fields:            priorityMarkerState{present: true, done: true},
			order:             priorityMarkerState{present: true, done: true},
			resolved:          priorityMarkerState{present: false},
			wantListingSource: listingStored,
			wantPageSource:    listingStored,
			wantPageServed:    true,
		},
		{
			name:              "missing members marker falls back to walk everywhere",
			members:           priorityMarkerState{present: false},
			fields:            priorityMarkerState{present: true, done: true},
			order:             priorityMarkerState{present: true, done: true},
			resolved:          priorityMarkerState{present: true, done: true},
			wantListingSource: listingWalk,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
	}

	allKeys := []string{fixture.hidden, fixture.visible, fixture.visiblePeer}
	publicGet := func(path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, fixture.rig.handler, http.MethodGet, path, nil, brokerTestPerson)
	}
	for _, tc := range cases {
		t.Run("all-public/"+tc.name, func(t *testing.T) {
			fixture.setMarkers(t, ctx, tc.members, tc.fields, tc.order, tc.resolved)
			fixture.assertPrioritiesTotal(t, brokerTestPerson, len(allKeys), false)
			fixture.resetCaches()
			fixture.assertPagedListingAndCursor(t, publicGet, allKeys, true, tc.wantPageServed, false)
			fixture.resetCaches()
			if got := fixture.rig.served.listingSource(viewerCtx, true); got != tc.wantListingSource {
				t.Errorf("listingSource = %v, want %v", got, tc.wantListingSource)
			}
			fixture.resetCaches()
			if gotSource, gotServed := fixture.rig.served.priorityPageSource(viewerCtx); gotSource != tc.wantPageSource || gotServed != tc.wantPageServed {
				t.Errorf("priorityPageSource = (%v, %t), want (%v, %t)", gotSource, gotServed, tc.wantPageSource, tc.wantPageServed)
			}
		})
	}
}

// assertListingsWithoutPriorities holds the listings of a limited member, whom the policy on priority_nodes shows no
// strategic priority: whichever source answers them, they name none, and no issue is listed under one.
func (f *closedPriorityMarkerRig) assertListingsWithoutPriorities(t *testing.T, get func(path string) *httptest.ResponseRecorder, wantKeys []string) {
	t.Helper()
	for _, listing := range []struct {
		path string
		keys []string
	}{
		{f.basePageTarget, nil},
		{"/api/v1/issues?project=" + brokerTestProject + "&advances=any&limit=50", nil},
		{"/api/v1/issues?project=" + brokerTestProject + "&advances=none&limit=50", wantKeys},
		{"/api/v1/issues?project=" + brokerTestProject + "&limit=50", wantKeys},
	} {
		response := get(listing.path)
		requireTaken(t, "a limited member's "+listing.path, response, http.StatusOK)
		if body := response.Body.String(); strings.Contains(body, f.priority.ID) || strings.Contains(body, f.hidden) {
			t.Errorf("%s names the priority or the hidden issue: %s", listing.path, body)
		}
		page := decodeBody[displaymodel.IssueSummaryPage](t, response)
		var keys []string
		for _, issue := range page.Issues {
			keys = append(keys, issue.Key)
			if len(issue.Advances) != 0 || issue.AdvancesRevision != 0 || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 {
				t.Errorf("%s: issue %s advances %v at revision %d with resolved_priority %v, want none at 0 and 1",
					listing.path, issue.Key, issue.Advances, issue.AdvancesRevision, issue.ResolvedPriority)
			}
		}
		slices.Sort(keys)
		if want := slices.Sorted(slices.Values(listing.keys)); !slices.Equal(keys, want) || page.Total != len(want) {
			t.Errorf("%s answers %v of %d, want %v", listing.path, keys, page.Total, want)
		}
	}
}

func TestPriorityConsumersReadClosedFillMarkersRestrictedAndLimitedViewers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newClosedPriorityMarkerRig(t, ctx)
	seedMember(t, fixture.rig.database, fixture.rig.deps, limitedPriorityMember, "restricted", brokerTestProject)
	fixture.rig.makePrivate(t)
	fixture.assertMarkersDenyAllVerbs(t, ctx, unlistedPerson)
	fixture.assertMarkersDenyAllVerbs(t, ctx, limitedPriorityMember)

	visibleKeys := []string{fixture.visible, fixture.visiblePeer}
	restrictedGet := func(path string) *httptest.ResponseRecorder {
		return fixture.rig.send(t, scopedToken, http.MethodGet, path, nil)
	}
	limitedGet := func(path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, fixture.rig.handler, http.MethodGet, path, nil, limitedPriorityMember)
	}

	for _, tc := range []struct {
		name                             string
		members, fields, order, resolved priorityMarkerState
		wantPageServed                   bool
	}{
		{"not-started", priorityMarkerState{present: true}, priorityMarkerState{present: true}, priorityMarkerState{present: true}, priorityMarkerState{present: true}, false},
		{"in-progress", priorityMarkerState{present: true, cursor: "SECRET-CURSOR-1"}, priorityMarkerState{present: true, cursor: "SECRET-CURSOR-2"}, priorityMarkerState{present: true, cursor: "SECRET-CURSOR-3"}, priorityMarkerState{present: true, cursor: "SECRET-CURSOR-4"}, false},
		{"all-completed", priorityMarkerState{present: true, cursor: "SECRET-CURSOR-1", done: true}, priorityMarkerState{present: true, cursor: "SECRET-CURSOR-2", done: true}, priorityMarkerState{present: true, cursor: "SECRET-CURSOR-3", done: true}, priorityMarkerState{present: true, cursor: "SECRET-CURSOR-4", done: true}, true},
		{"missing-order", priorityMarkerState{present: true, done: true}, priorityMarkerState{present: true, done: true}, priorityMarkerState{present: false}, priorityMarkerState{present: true, done: true}, false},
		{"missing-fields", priorityMarkerState{present: true, done: true}, priorityMarkerState{present: false}, priorityMarkerState{present: true, done: true}, priorityMarkerState{present: true, done: true}, false},
		{"missing-resolved", priorityMarkerState{present: true, done: true}, priorityMarkerState{present: true, done: true}, priorityMarkerState{present: true, done: true}, priorityMarkerState{present: false}, true},
		{"missing-members", priorityMarkerState{present: false}, priorityMarkerState{present: true, done: true}, priorityMarkerState{present: true, done: true}, priorityMarkerState{present: true, done: true}, false},
	} {
		t.Run("restricted-viewer/"+tc.name, func(t *testing.T) {
			fixture.setMarkers(t, ctx, tc.members, tc.fields, tc.order, tc.resolved)
			fixture.assertPrioritiesTotal(t, unlistedPerson, len(visibleKeys), true)
			fixture.resetCaches()
			fixture.assertPagedListingAndCursor(t, restrictedGet, visibleKeys, false, tc.wantPageServed, true)
			fixture.resetCaches()
			fixture.assertListingsWithoutPriorities(t, limitedGet, visibleKeys)
		})
	}
}

// TestALimitedMemberReadsNoStrategicPriorityOfAnIssue reads one visible issue, which states a strategic priority and
// inherits another from a hidden parent, by the issue read and by each filter of the lists. The full member who does not
// see the parent either is the control: he reads the priorities where the limited member reads none.
func TestALimitedMemberReadsNoStrategicPriorityOfAnIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, limitedPriorityMember, "restricted", brokerTestProject)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	const own, above = "limited-goal-own", "limited-goal-above"
	for _, goal := range []string{own, above} {
		createTestPriority(t, rig.handler, map[string]any{"id": goal, "title": "Title of " + goal}, brokerTestPerson)
	}
	hidden := rig.issue(t, privateTestProject, "Hidden parent", map[string]any{"priority": 1, "advances": []string{above}})
	visible := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": hidden, "advances": []string{own}})
	cut := databaseCut(t, rig.database)
	awaitDatabasePast(t, rig.database, cut.Time())
	rig.makePrivate(t)

	// limited and full say whether the answer to each member holds the visible issue.
	type read struct {
		path          string
		limited, full bool
	}
	reads := []read{{"/api/v1/issues/" + visible, true, true}, {"/api/v2/issues/" + visible, true, true}}
	for _, version := range []string{"v1", "v2"} {
		list := "/api/" + version + "/issues?project=" + brokerTestProject
		reads = append(reads, read{list, true, true}, read{list + "&priority=1", true, true}, read{list + "&key=" + visible, true, true},
			read{list + "&limit=20", true, true}, read{list + "&advances=none", true, false},
			read{list + "&advances=any", false, true}, read{list + "&advances=" + own, false, true}, read{list + "&advances=any&own=true", false, true})
	}
	reads = append(reads, read{"/api/v1/issues?project=" + brokerTestProject + "&advances=" + above, false, true},
		read{"/api/v1/issues?advances=" + own + "&limit=20", false, true})
	for _, one := range slices.Clone(reads) {
		if strings.HasPrefix(one.path, "/api/v1/") {
			reads = append(reads, read{withAsOf(t, one.path, cut), one.limited, one.full})
		}
	}
	for _, one := range reads {
		for login, shown := range map[string]bool{limitedPriorityMember: false, unlistedPerson: true} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, one.path, nil, login)
			requireTaken(t, login+" reads "+one.path, response, http.StatusOK)
			body := response.Body.String()
			holds := one.limited
			if shown {
				holds = one.full
			}
			if got := strings.Contains(body, `"key":"`+visible+`"`); got != holds {
				t.Errorf("%s reads %s and it holds %s: %t, want %t: %s", login, one.path, visible, got, holds, body)
			}
			if holds && !strings.Contains(body, `"resolved_priority":1`) {
				t.Errorf("%s reads %s without the numeric priority that %s inherits: %s", login, one.path, visible, body)
			}
			if strings.Contains(body, `"`+own+`"`) != (shown && holds) || !shown && strings.Contains(body, above) || strings.Contains(body, hidden) {
				t.Errorf("%s reads %s, want its strategic priorities shown=%t and never the hidden parent: %s", login, one.path, shown && holds, body)
			}
		}
	}
}
