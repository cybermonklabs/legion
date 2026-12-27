package api

import (
	"context"
	"errors"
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
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestPriorityConsumersReadClosedFillMarkersThroughOwnerHelper(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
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

	markers := []string{
		"priority_members_fill",
		"priority_members_fields_fill",
		"priority_members_order_fill",
		"issue_resolved_fill",
	}
	for _, name := range markers {
		table := pgx.Identifier{"public", name}.Sanitize()
		for _, statement := range []string{
			`alter table ` + table + ` enable row level security`,
			`drop policy if exists dispatch_row_security on ` + table,
			`create policy dispatch_row_security on ` + table + ` to dispatch_app using (false) with check (false)`,
			`drop policy if exists dispatch_other_roles on ` + table,
			`create policy dispatch_other_roles on ` + table + ` using (not (select public.dispatch_request_role()))`,
		} {
			if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}

	viewerCtx := withRequestViewer(rig.served.requestContext(ctx), model.BrowserActor(brokerTestPerson))
	for _, name := range markers {
		table := pgx.Identifier{"public", name}.Sanitize()
		var count int
		if err := rig.served.deps.Store.Pool.QueryRow(viewerCtx, `select count(*) from `+table).Scan(&count); err != nil {
			t.Fatalf("direct request read of %s: %v", name, err)
		}
		if count != 0 {
			t.Fatalf("direct request read of %s saw %d rows, want 0", name, count)
		}
		tag, err := rig.served.deps.Store.Pool.Exec(viewerCtx, `delete from `+table)
		if err != nil {
			t.Fatalf("direct request delete of %s: %v", name, err)
		}
		if tag.RowsAffected() != 0 {
			t.Fatalf("direct request delete of %s affected %d rows, want 0", name, tag.RowsAffected())
		}
		_, err = rig.served.deps.Store.Pool.Exec(viewerCtx, `insert into `+table+` (singleton, migration_xid) values (true, '0'::xid8)`)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.InsufficientPrivilege {
			t.Fatalf("direct request insert into %s returned %v, want SQLSTATE 42501", name, err)
		}
	}

	resetCaches := func() {
		for _, cache := range []*fillRecordRead{
			&rig.served.priorityMembers,
			&rig.served.priorityMembersFields,
			&rig.served.priorityMembersOrder,
			&rig.served.issueResolved,
		} {
			cache.filled.Store(false)
			cache.rereadAt.Store(0)
		}
	}

	type markerState struct {
		present bool
		cursor  string
		done    bool
	}
	setMarkers := func(members, fields, order, resolved markerState) {
		t.Helper()
		for _, item := range []struct {
			table string
			state markerState
		}{
			{"priority_members_fill", members},
			{"priority_members_fields_fill", fields},
			{"priority_members_order_fill", order},
			{"issue_resolved_fill", resolved},
		} {
			table := pgx.Identifier{"public", item.table}.Sanitize()
			if _, err := rig.database.Pool.Exec(ctx, `delete from `+table); err != nil {
				t.Fatalf("clear %s: %v", item.table, err)
			}
			if !item.state.present {
				continue
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into `+table+` (singleton, cursor, migration_xid, done, completed_at)
				values (true, $1, '0'::xid8, $2, case when $2 then now() end)
			`, item.state.cursor, item.state.done); err != nil {
				t.Fatalf("seed %s: %v", item.table, err)
			}
		}
		resetCaches()
	}

	assertPrioritiesTotal := func(login string, wantTotal int, forbidHidden bool) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/priorities", nil, login)
		requireTaken(t, "read priorities through closed markers", response, http.StatusOK)
		if strings.Contains(response.Body.String(), "SECRET-CURSOR") {
			t.Errorf("priorities response leaked marker cursor: %s", response.Body)
		}
		if forbidHidden && strings.Contains(response.Body.String(), hidden) {
			t.Errorf("priorities response disclosed hidden issue %s: %s", hidden, response.Body)
		}
		body := decodeBody[displaymodel.Priorities](t, response)
		row := priorityRow(t, body, priority.ID)
		total := 0
		for _, count := range row.Work.ByStatus {
			total += count
		}
		if total != wantTotal {
			t.Errorf("priority %s by_status total = %d (%v), want %d", priority.ID, total, row.Work.ByStatus, wantTotal)
		}
	}

	fallbackCursor := priorityPageCursorOf(displaymodel.IssueSummary{
		Key: visible, Status: model.IssueStatuses[0], Rank: "U", CreatedAt: time.Now().UTC(),
	})
	basePageTarget := "/api/v1/issues?advances=" + priority.ID + "&limit=1"

	assertPagedListingAndCursor := func(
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
			if row.Key == visible || row.Key == visiblePeer {
				if wantSource {
					if row.PriorityFrom == nil || *row.PriorityFrom != hidden {
						t.Errorf("issue %s priority_from = %v, want %s", row.Key, row.PriorityFrom, hidden)
					}
				} else if row.PriorityFrom != nil || row.Parent != nil {
					t.Errorf("issue %s disclosed hidden ancestry: priority_from=%v parent=%v", row.Key, row.PriorityFrom, row.Parent)
				}
			}
		}

		var offsetKeys []string
		var firstNextAfter string
		for offset := range wantTotal {
			response := get(fmt.Sprintf("%s&offset=%d", basePageTarget, offset))
			requireTaken(t, fmt.Sprintf("paged listing offset=%d", offset), response, http.StatusOK)
			if strings.Contains(response.Body.String(), "SECRET-CURSOR") {
				t.Errorf("paged listing leaked marker cursor: %s", response.Body)
			}
			if forbidHidden && strings.Contains(response.Body.String(), hidden) {
				t.Errorf("paged listing disclosed hidden issue %s: %s", hidden, response.Body)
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
			refused := get(basePageTarget + "&after=" + url.QueryEscape(fallbackCursor))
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
		first := get(basePageTarget + "&offset=0")
		requireTaken(t, "cursor walk opening page", first, http.StatusOK)
		page := decodeBody[displaymodel.IssueSummaryPage](t, first)
		cursorKeys = append(cursorKeys, page.Issues[0].Key)
		after := page.NextAfter
		for step := 1; step < wantTotal; step++ {
			if after == "" {
				t.Fatalf("cursor walk ended early at step %d of %d", step, wantTotal)
			}
			response := get(basePageTarget + "&after=" + url.QueryEscape(after))
			requireTaken(t, fmt.Sprintf("cursor walk step %d", step), response, http.StatusOK)
			if strings.Contains(response.Body.String(), "SECRET-CURSOR") {
				t.Errorf("cursor walk leaked marker cursor: %s", response.Body)
			}
			if forbidHidden && strings.Contains(response.Body.String(), hidden) {
				t.Errorf("cursor walk disclosed hidden issue %s: %s", hidden, response.Body)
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

	cases := []struct {
		name                             string
		members, fields, order, resolved markerState
		wantListingSource                issueListingSource
		wantPageSource                   issueListingSource
		wantPageServed                   bool
	}{
		{
			name:              "not-started",
			members:           markerState{present: true},
			fields:            markerState{present: true},
			order:             markerState{present: true},
			resolved:          markerState{present: true},
			wantListingSource: listingWalk,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "in-progress",
			members:           markerState{present: true, cursor: "SECRET-CURSOR-1"},
			fields:            markerState{present: true, cursor: "SECRET-CURSOR-2"},
			order:             markerState{present: true, cursor: "SECRET-CURSOR-3"},
			resolved:          markerState{present: true, cursor: "SECRET-CURSOR-4"},
			wantListingSource: listingWalk,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "members done only",
			members:           markerState{present: true, cursor: "SECRET-CURSOR-1", done: true},
			fields:            markerState{present: true, cursor: "SECRET-CURSOR-2"},
			order:             markerState{present: true, cursor: "SECRET-CURSOR-3"},
			resolved:          markerState{present: true, cursor: "SECRET-CURSOR-4"},
			wantListingSource: listingStored,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "members and resolved done",
			members:           markerState{present: true, cursor: "SECRET-CURSOR-1", done: true},
			fields:            markerState{present: true, cursor: "SECRET-CURSOR-2"},
			order:             markerState{present: true, cursor: "SECRET-CURSOR-3"},
			resolved:          markerState{present: true, cursor: "SECRET-CURSOR-4", done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "members, resolved and fields done",
			members:           markerState{present: true, cursor: "SECRET-CURSOR-1", done: true},
			fields:            markerState{present: true, cursor: "SECRET-CURSOR-2", done: true},
			order:             markerState{present: true, cursor: "SECRET-CURSOR-3"},
			resolved:          markerState{present: true, cursor: "SECRET-CURSOR-4", done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "all four completed",
			members:           markerState{present: true, cursor: "SECRET-CURSOR-1", done: true},
			fields:            markerState{present: true, cursor: "SECRET-CURSOR-2", done: true},
			order:             markerState{present: true, cursor: "SECRET-CURSOR-3", done: true},
			resolved:          markerState{present: true, cursor: "SECRET-CURSOR-4", done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingResolved,
			wantPageServed:    true,
		},
		{
			name:              "missing order marker falls back to listing page only",
			members:           markerState{present: true, done: true},
			fields:            markerState{present: true, done: true},
			order:             markerState{present: false},
			resolved:          markerState{present: true, done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "missing fields marker falls back to unserved page",
			members:           markerState{present: true, done: true},
			fields:            markerState{present: false},
			order:             markerState{present: true, done: true},
			resolved:          markerState{present: true, done: true},
			wantListingSource: listingResolved,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
		{
			name:              "missing issue_resolved marker falls back to listingStored",
			members:           markerState{present: true, done: true},
			fields:            markerState{present: true, done: true},
			order:             markerState{present: true, done: true},
			resolved:          markerState{present: false},
			wantListingSource: listingStored,
			wantPageSource:    listingStored,
			wantPageServed:    true,
		},
		{
			name:              "missing members marker falls back to walk everywhere",
			members:           markerState{present: false},
			fields:            markerState{present: true, done: true},
			order:             markerState{present: true, done: true},
			resolved:          markerState{present: true, done: true},
			wantListingSource: listingWalk,
			wantPageSource:    listingWalk,
			wantPageServed:    false,
		},
	}

	allKeys := []string{hidden, visible, visiblePeer}
	publicGet := func(path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, brokerTestPerson)
	}
	for _, tc := range cases {
		t.Run("all-public/"+tc.name, func(t *testing.T) {
			setMarkers(tc.members, tc.fields, tc.order, tc.resolved)
			assertPrioritiesTotal(brokerTestPerson, len(allKeys), false)
			resetCaches()
			assertPagedListingAndCursor(publicGet, allKeys, true, tc.wantPageServed, false)
			resetCaches()
			if got := rig.served.listingSource(viewerCtx, true); got != tc.wantListingSource {
				t.Errorf("listingSource = %v, want %v", got, tc.wantListingSource)
			}
			resetCaches()
			if gotSource, gotServed := rig.served.priorityPageSource(viewerCtx); gotSource != tc.wantPageSource || gotServed != tc.wantPageServed {
				t.Errorf("priorityPageSource = (%v, %t), want (%v, %t)", gotSource, gotServed, tc.wantPageSource, tc.wantPageServed)
			}
		})
	}

	rig.makePrivate(t)
	visibleKeys := []string{visible, visiblePeer}
	restrictedGet := func(path string) *httptest.ResponseRecorder {
		return rig.send(t, scopedToken, http.MethodGet, path, nil)
	}
	for _, tc := range []struct {
		name                             string
		members, fields, order, resolved markerState
		wantPageServed                   bool
	}{
		{"not-started", markerState{present: true}, markerState{present: true}, markerState{present: true}, markerState{present: true}, false},
		{"in-progress", markerState{present: true, cursor: "SECRET-CURSOR-1"}, markerState{present: true, cursor: "SECRET-CURSOR-2"}, markerState{present: true, cursor: "SECRET-CURSOR-3"}, markerState{present: true, cursor: "SECRET-CURSOR-4"}, false},
		{"all-completed", markerState{present: true, cursor: "SECRET-CURSOR-1", done: true}, markerState{present: true, cursor: "SECRET-CURSOR-2", done: true}, markerState{present: true, cursor: "SECRET-CURSOR-3", done: true}, markerState{present: true, cursor: "SECRET-CURSOR-4", done: true}, true},
		{"missing-order", markerState{present: true, done: true}, markerState{present: true, done: true}, markerState{present: false}, markerState{present: true, done: true}, false},
		{"missing-fields", markerState{present: true, done: true}, markerState{present: false}, markerState{present: true, done: true}, markerState{present: true, done: true}, false},
		{"missing-resolved", markerState{present: true, done: true}, markerState{present: true, done: true}, markerState{present: true, done: true}, markerState{present: false}, true},
		{"missing-members", markerState{present: false}, markerState{present: true, done: true}, markerState{present: true, done: true}, markerState{present: true, done: true}, false},
	} {
		t.Run("restricted-viewer/"+tc.name, func(t *testing.T) {
			setMarkers(tc.members, tc.fields, tc.order, tc.resolved)
			assertPrioritiesTotal(unlistedPerson, len(visibleKeys), true)
			resetCaches()
			assertPagedListingAndCursor(restrictedGet, visibleKeys, false, tc.wantPageServed, true)
		})
	}
}
