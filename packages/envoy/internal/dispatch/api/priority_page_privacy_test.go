package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const limitedPriorityMember = "limited-priority@example.com"

type priorityPrivacyRig struct {
	rig                          *privateProjectRig
	priority                     string
	hidden, visible, visiblePeer string
}

func newPriorityPrivacyRig(t *testing.T) *priorityPrivacyRig {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	priority := createTestPriority(t, rig.handler, map[string]any{
		"id": "privacy-priority", "title": "Privacy priority", "owner": brokerTestPerson,
	}, brokerTestPerson).ID
	hidden := rig.issue(t, privateTestProject, "Private priority source", map[string]any{
		"priority": 1, "advances": []string{priority},
	})
	below := func(title string) string {
		return rig.issue(t, brokerTestProject, title, map[string]any{"parent": hidden, "advances": []string{priority}})
	}
	return &priorityPrivacyRig{
		rig: rig, priority: priority, hidden: hidden,
		visible: below("Visible priority work"), visiblePeer: below("Second visible priority work"),
	}
}

func (f *priorityPrivacyRig) requirePrioritiesTotal(t *testing.T, login string, want int, forbidHidden bool) {
	t.Helper()
	response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/priorities", nil, login)
	requireTaken(t, "read priorities", response, http.StatusOK)
	if forbidHidden && strings.Contains(response.Body.String(), f.hidden) {
		t.Errorf("priorities response disclosed hidden issue %s: %s", f.hidden, response.Body)
	}
	row := priorityRow(t, decodeBody[displaymodel.Priorities](t, response), f.priority)
	total := 0
	for _, count := range row.Work.ByStatus {
		total += count
	}
	if total != want {
		t.Errorf("priority %s by_status total = %d (%v), want %d", f.priority, total, row.Work.ByStatus, want)
	}
}

func (f *priorityPrivacyRig) requirePages(t *testing.T, get func(path string) *httptest.ResponseRecorder, want []string, sourceShown bool) {
	t.Helper()
	want = slices.Sorted(slices.Values(want))
	target := "/api/v1/issues?advances=" + f.priority + "&limit=1"
	pageAt := func(what, path string) displaymodel.IssueSummaryPage {
		t.Helper()
		response := get(path)
		requireTaken(t, what, response, http.StatusOK)
		if !sourceShown && strings.Contains(response.Body.String(), f.hidden) {
			t.Errorf("%s disclosed hidden issue %s: %s", what, f.hidden, response.Body)
		}
		page := decodeBody[displaymodel.IssueSummaryPage](t, response)
		if page.Total != len(want) || len(page.Issues) != 1 {
			t.Fatalf("%s answered total=%d len=%d, want total=%d len=1: %s", what, page.Total, len(page.Issues), len(want), response.Body)
		}
		row := page.Issues[0]
		if row.ResolvedPriority == nil || *row.ResolvedPriority != 1 {
			t.Errorf("issue %s resolved_priority = %v, want 1", row.Key, row.ResolvedPriority)
		}
		switch {
		case row.Key == f.hidden:
		case sourceShown:
			if row.PriorityFrom == nil || *row.PriorityFrom != f.hidden {
				t.Errorf("issue %s priority_from = %v, want %s", row.Key, row.PriorityFrom, f.hidden)
			}
		case row.PriorityFrom != nil || row.Parent != nil:
			t.Errorf("issue %s disclosed hidden ancestry: priority_from=%v parent=%v", row.Key, row.PriorityFrom, row.Parent)
		}
		return page
	}

	var byOffset, byCursor []string
	for offset := range len(want) {
		page := pageAt(fmt.Sprintf("the page at offset %d", offset), fmt.Sprintf("%s&offset=%d", target, offset))
		byOffset = append(byOffset, page.Issues[0].Key)
	}
	page := pageAt("the first page of the cursor walk", target+"&offset=0")
	byCursor = append(byCursor, page.Issues[0].Key)
	for step := 1; step < len(want); step++ {
		if page.NextAfter == "" {
			t.Fatalf("the cursor walk ended after %d of %d pages", step, len(want))
		}
		page = pageAt(fmt.Sprintf("cursor page %d", step), target+"&after="+url.QueryEscape(page.NextAfter))
		byCursor = append(byCursor, page.Issues[0].Key)
	}
	if page.NextAfter != "" {
		t.Errorf("the cursor walk still answered next_after = %q after its last issue", page.NextAfter)
	}
	for walk, got := range map[string][]string{"offset": byOffset, "cursor": byCursor} {
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("the pages by %s hold %v, want %v", walk, got, want)
		}
	}
}

func TestAPrioritysPagesAndCountsWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	f := newPriorityPrivacyRig(t)
	every := []string{f.hidden, f.visible, f.visiblePeer}
	f.requirePrioritiesTotal(t, brokerTestPerson, len(every), false)
	f.requirePages(t, func(path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, brokerTestPerson)
	}, every, true)
}

func TestAPrioritysPagesHoldBackAHiddenProjectsIssues(t *testing.T) {
	t.Parallel()
	f := newPriorityPrivacyRig(t)
	seedMember(t, f.rig.database, f.rig.deps, limitedPriorityMember, "restricted", brokerTestProject)
	f.rig.makePrivate(t)
	shown := []string{f.visible, f.visiblePeer}

	var membersProtected bool
	if err := f.rig.database.Pool.QueryRow(t.Context(), `select relrowsecurity from pg_catalog.pg_class
		where oid = 'public.priority_members'::regclass`).Scan(&membersProtected); err != nil {
		t.Fatalf("read whether priority_members has row security: %v", err)
	}
	counted := len(shown)
	if !membersProtected {
		counted++
	}
	f.requirePrioritiesTotal(t, unlistedPerson, counted, true)
	for _, reader := range []struct {
		name string
		get  func(path string) *httptest.ResponseRecorder
	}{
		{"a token that names its own project", func(path string) *httptest.ResponseRecorder {
			return f.rig.send(t, scopedToken, http.MethodGet, path, nil)
		}},
		{"a limited member", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, limitedPriorityMember)
		}},
	} {
		t.Run(reader.name, func(t *testing.T) { f.requirePages(t, reader.get, shown, false) })
	}
}
