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

// requireListingsWithoutPriorities holds the listings of a limited member, whom the policy on priority_nodes shows no
// strategic priority: they name none, and no issue is listed under one.
func (f *priorityPrivacyRig) requireListingsWithoutPriorities(t *testing.T, login string, want []string) {
	t.Helper()
	project := "/api/v1/issues?project=" + brokerTestProject
	for _, listing := range []struct {
		path string
		keys []string
	}{
		{"/api/v1/issues?advances=" + f.priority + "&limit=1", nil},
		{project + "&advances=any&limit=50", nil},
		{project + "&advances=none&limit=50", want},
		{project + "&limit=50", want},
	} {
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, listing.path, nil, login)
		requireTaken(t, "a limited member's "+listing.path, response, http.StatusOK)
		if body := response.Body.String(); strings.Contains(body, f.priority) || strings.Contains(body, f.hidden) {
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

	f.requirePrioritiesTotal(t, unlistedPerson, len(shown), true)
	t.Run("a token that names its own project", func(t *testing.T) {
		f.requirePages(t, func(path string) *httptest.ResponseRecorder {
			return f.rig.send(t, scopedToken, http.MethodGet, path, nil)
		}, shown, false)
	})
	t.Run("a limited member", func(t *testing.T) { f.requireListingsWithoutPriorities(t, limitedPriorityMember, shown) })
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
