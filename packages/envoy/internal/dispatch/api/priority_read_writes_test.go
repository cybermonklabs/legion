//go:build !race

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite compares the four route forms
// and the stored projection against the same fixture before and after each of its writers.
func TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite(t *testing.T) {
	t.Parallel()
	t.Run("small", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		seedSmallPriorityWriteFixture(t, handler, database)
		checkPriorityWrites(t, handler, database, true)
	})
	t.Run("corpus", func(t *testing.T) {
		corpus := seedPrioritiesReadCorpus(t)
		t.Log(corpus.census)
		corpus.census.hold(t)
		handler, _, _ := newTestServer(t, testServerOptions{store: corpus.database})
		checkPriorityWrites(t, handler, corpus.database, false)
	})
	t.Run("copy", func(t *testing.T) {
		url := os.Getenv("DISPATCH_PRIORITIES_FIXTURE_URL")
		if url == "" {
			t.Skip("DISPATCH_PRIORITIES_FIXTURE_URL does not name a disposable copy")
		}
		database, err := store.Open(t.Context(), url)
		if err != nil {
			t.Fatalf("open the disposable priorities fixture: %v", err)
		}
		t.Cleanup(database.Pool.Close)
		_, err = database.Pool.Exec(t.Context(), `
			update issues set closed_at = now() - interval '7 days 12 hours'
			where closed_at between now() - interval '7 days 12 hours' and now() - interval '6 days 12 hours'
		`)
		if err != nil {
			t.Fatalf("hold the copy's closed times away from the seven-day edge: %v", err)
		}
		handler, _, _ := newTestServer(t, testServerOptions{store: database})
		checkPriorityWrites(t, handler, database, false)
	})
}

// seedSmallPriorityWriteFixture uses the API to make five live priorities, a gone priority with
// members, and issues in every status. Only the old close needs a clock adjustment in SQL.
func seedSmallPriorityWriteFixture(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	createTestProject(t, handler, "CORE", "SIDE")
	ids := []string{"compiler", "delivery", "editor", "runner", "storage", "retired"}
	for _, id := range ids {
		createTestPriority(t, handler, map[string]any{"id": id, "title": id, "description": "# Why\n\nWork for " + id + "."}, "alice")
	}
	root := seedPriorityIssue(t, handler, "CORE", "Compiler root", "in_progress", "", ids[:1])
	child := seedPriorityIssue(t, handler, "CORE", "Compiler child", "todo", root, ids[:1])
	seedPriorityIssue(t, handler, "CORE", "Compiler next step", "in_progress", child, nil)
	seedPriorityIssue(t, handler, "CORE", "Compiler finished recently", "done", root, nil)
	for _, item := range []struct{ project, title, status, id string }{
		{"SIDE", "Delivery root", "testing", "delivery"},
		{"SIDE", "Editor root", "retro", "editor"},
		{"CORE", "Runner root", "icebox", "runner"},
		{"CORE", "Storage root", "backlog", "storage"},
		{"CORE", "Retired root", "in_progress", "retired"},
	} {
		seedPriorityIssue(t, handler, item.project, item.title, item.status, "", []string{item.id})
	}
	seedPriorityIssue(t, handler, "CORE", "Compiler in review", "needs_review", root, nil)
	old := seedPriorityIssue(t, handler, "CORE", "Compiler finished long ago", "done", root, nil)
	ageSeededIssue(t, database, old, time.Now().Add(-9*24*time.Hour))
	mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/claim", map[string]any{}, http.StatusOK)
	mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/asks", map[string]any{"question": "Which compiler?"}, http.StatusCreated)
	mustPriorityWrite(t, handler, http.MethodDelete, "/api/v1/priorities/retired", nil, http.StatusNoContent)
	seedPriorityIssue(t, handler, "CORE", "Unplaced in-flight leaf", "in_progress", "", nil)
	independent := seedPriorityIssue(t, handler, "CORE", "Unplaced subtree root", "triage", "", nil)
	seedPriorityIssue(t, handler, "CORE", "Unplaced subtree child", "todo", independent, nil)
	parent := seedPriorityIssue(t, handler, "CORE", "Depth boundary root", "todo", "", nil)
	for depth := 1; depth <= 32; depth++ {
		parent = seedPriorityIssue(t, handler, "CORE", fmt.Sprintf("Depth boundary issue %d", depth), "", parent, nil)
	}
}

// mustPriorityWrite makes one requested change and refuses a response that did not write it.
func mustPriorityWrite(t *testing.T, handler http.Handler, method, path string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, method, path, body, "alice")
	if response.Code != want {
		t.Fatalf("%s %s: status=%d body=%.1000s, want %d", method, path, response.Code, response.Body.String(), want)
	}
	return response
}

// checkPriorityWrites runs the same ordered writes in each fixture. The oracle reads only committed
// base tables after each write; a missing projection does not stop the two read comparisons.
func checkPriorityWrites(t *testing.T, handler http.Handler, database *store.Store, small bool) {
	t.Helper()
	frozen := directServer(Deps{Store: database})
	var raw prioritytest.RawRows
	var members []prioritytest.Member
	check := func(t *testing.T) {
		t.Helper()
		raw = prioritytest.ReadRawRows(t, database.Pool)
		members = prioritytest.ExpectedMembers(raw)
		comparePriorityWriteReads(t, handler, frozen, expectedPriorityWork(raw, members, time.Now()))
		prioritytest.CheckMembers(t, database.Pool, members)
	}
	t.Run("fixture", check)
	target := pickPriorityWriteTargets(t, database, raw, members)
	if small && target.chainDepth != 32 {
		t.Fatalf("small fixture's longest chain has %d links, want 32", target.chainDepth)
	}
	patch := func(t *testing.T, key, field string, value any) {
		t.Helper()
		mustPriorityWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{field: value}, http.StatusOK)
	}
	create := func(t *testing.T, title, field string, value any) string {
		t.Helper()
		return createAdvancingIssue(t, handler, map[string]any{
			"project": target.project, "title": title, "force": true, field: value,
		}, "alice").Key
	}
	var askID, newOrigin string
	for _, row := range []struct {
		name  string
		write func(*testing.T)
	}{
		{"parent-set", func(t *testing.T) { patch(t, target.unplaced, "parent", target.member) }},
		{"parent-moved", func(t *testing.T) { patch(t, target.moving, "parent", target.newParent) }},
		{"parent-cleared", func(t *testing.T) { patch(t, target.unplaced, "parent", nil) }},
		{"status", func(t *testing.T) { patch(t, target.member, "status", "icebox") }},
		{"close", func(t *testing.T) { patch(t, target.member, "status", "done") }},
		{"reopen", func(t *testing.T) { patch(t, target.member, "status", "in_progress") }},
		{"advance", func(t *testing.T) { patch(t, target.subtree, "advances", []string{target.priority}) }},
		{"retract", func(t *testing.T) { patch(t, target.subtree, "advances", []string{}) }},
		{"advance-on-create", func(t *testing.T) { newOrigin = create(t, "New own relation", "advances", []string{target.priority}) }},
		// The member just created has a route-assigned rank at the end of the board.
		// The corpus's synthetic ranks sort for reads but are not base62 rank boundaries.
		{"create-under-member", func(t *testing.T) { create(t, "New inherited relation", "parent", newOrigin) }},
		{"move-to-another-project", func(t *testing.T) {
			result, err := database.Pool.Exec(t.Context(), `update issues set project_key = $1 where key = $2`, target.otherProject, target.projectMove)
			if err != nil || result.RowsAffected() != 1 {
				t.Fatalf("move %s to %s: %s, %v", target.projectMove, target.otherProject, result, err)
			}
		}},
		{"claim", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+target.member+"/claim", map[string]any{}, http.StatusOK)
		}},
		{"release", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodDelete, "/api/v1/issues/"+target.member+"/claim", nil, http.StatusOK)
		}},
		{"ask-open", func(t *testing.T) {
			response := mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+target.member+"/asks",
				map[string]any{"question": "Which revision should we ship?"}, http.StatusCreated)
			askID = decodeBody[model.Ask](t, response).ID
		}},
		{"ask-answer", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"text": "Ship the latest revision."}, http.StatusOK)
		}},
		{"event", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+target.member+"/comments", map[string]any{"body": "The revision is ready."}, http.StatusCreated)
		}},
		{"priority-gone", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodDelete, "/api/v1/priorities/"+target.priority, nil, http.StatusNoContent)
		}},
		{"priority-live", func(t *testing.T) {
			ctx := t.Context()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if err := prioritystore.SetState(ctx, tx, target.priority, prioritystore.StateLive, model.Actor{Kind: "user", ID: "alice"}, time.Now()); err != nil {
				t.Fatalf("restore priority %s: %v", target.priority, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the restore of %s: %v", target.priority, err)
			}
		}},
		{"parked-origin", func(t *testing.T) { patch(t, newOrigin, "status", "backlog") }},
		{"chain-at-cap", func(t *testing.T) {
			t.Logf("state a new relation at the root of a chain of %d links", target.chainDepth)
			patch(t, target.chainRoot, "advances", target.chainAdvances)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.write(t)
			check(t)
		})
	}
}

// priorityWriteTargets holds the roles selected by the fixture's graph, not names of its rows.
// Paired writes share a target so the second reverses the first.
type priorityWriteTargets struct {
	unplaced, member, moving, newParent, subtree string
	project, projectMove, otherProject, priority string
	chainRoot                                    string
	chainDepth                                   int
	chainAdvances                                []string
}

// pickPriorityWriteTargets finds public write targets. In particular, a reparent must change
// membership without making a cycle or extending a chain beyond the depth limit.
func pickPriorityWriteTargets(t *testing.T, database *store.Store, raw prioritytest.RawRows, members []prioritytest.Member) priorityWriteTargets {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select key from projects where visibility = 'public' order by key collate "C"`)
	if err != nil {
		t.Fatalf("read the fixture's public projects: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the fixture's public projects: %v", err)
	}
	public := make(map[string]bool, len(projects))
	for _, key := range projects {
		public[key] = true
	}
	keys := slices.Sorted(maps.Keys(raw.Issues))
	liveByIssue := make(map[string]map[string]bool)
	membersByPriority := make(map[string]int)
	for _, member := range members {
		if raw.PriorityStates[member.PriorityID] != prioritystore.StateLive {
			continue
		}
		if liveByIssue[member.IssueKey] == nil {
			liveByIssue[member.IssueKey] = make(map[string]bool)
		}
		liveByIssue[member.IssueKey][member.PriorityID] = true
		membersByPriority[member.PriorityID]++
	}
	var liveIDs []string
	for id, state := range raw.PriorityStates {
		if state == prioritystore.StateLive {
			liveIDs = append(liveIDs, id)
		}
	}
	slices.Sort(liveIDs)
	var target priorityWriteTargets
	for _, id := range liveIDs {
		if membersByPriority[id] > membersByPriority[target.priority] {
			target.priority = id
		}
	}
	// Walk from each issue to its root once to count descendants and measure each subtree.
	depth, height, descendants := map[string]int{}, map[string]int{}, map[string]int{}
	numbers := make(map[string]map[int]bool)
	for _, key := range keys {
		issue := raw.Issues[key]
		if numbers[issue.Project] == nil {
			numbers[issue.Project] = make(map[int]bool)
		}
		numbers[issue.Project][issue.Number] = true
		for above, n := issue, 0; ; n++ {
			if n > parentDepthCap {
				t.Fatalf("%s has a chain longer than %d links", key, parentDepthCap)
			}
			if n > 0 {
				descendants[above.Key]++
				height[above.Key] = max(height[above.Key], n)
			}
			if above.Parent == nil {
				depth[key] = n
				if public[above.Project] && above.ClosedAt == nil && len(liveByIssue[above.Key]) < len(liveIDs) && n > target.chainDepth {
					target.chainRoot, target.chainDepth = above.Key, n
				}
				break
			}
			var found bool
			above, found = raw.Issues[*above.Parent]
			if !found {
				t.Fatalf("%s has a parent missing from the fixture", key)
			}
		}
	}
	// Membership on the root is all own; keep those relations and name one more live priority.
	for _, id := range liveIDs {
		if _, held := liveByIssue[target.chainRoot][id]; held {
			target.chainAdvances = append(target.chainAdvances, id)
		}
	}
	for _, id := range liveIDs {
		if _, held := liveByIssue[target.chainRoot][id]; !held {
			target.chainAdvances = append(target.chainAdvances, id)
			break
		}
	}
	// Root or child, the same public member can exercise changes to its copied facts.
	for _, key := range keys {
		i := raw.Issues[key]
		if public[i.Project] && len(liveByIssue[key]) > 0 && i.Status == "in_progress" && i.ClosedAt == nil && i.ClaimedBy == nil && depth[key] < parentDepthCap &&
			(target.member == "" || descendants[key] < descendants[target.member]) {
			target.member, target.project = key, i.Project
		}
	}
	for _, key := range keys {
		i := raw.Issues[key]
		if !public[i.Project] || i.ClosedAt != nil {
			continue
		}
		if len(liveByIssue[key]) == 0 && key != target.chainRoot {
			if target.unplaced == "" && descendants[key] == 0 && slices.Contains(model.IssueStatusesInFlight, i.Status) {
				target.unplaced = key
			}
			if descendants[key] > descendants[target.subtree] {
				target.subtree = key
			}
		}
		if target.projectMove == "" && key != target.member && len(liveByIssue[key]) > 0 {
			for _, other := range projects {
				if other != i.Project && other != target.project && !numbers[other][i.Number] {
					target.projectMove, target.otherProject = key, other
					break
				}
			}
		}
	}
	// parent-set first adds a leaf under member. Include that link in each affected height.
	for above, n := raw.Issues[target.member], 1; above.Key != ""; n++ {
		height[above.Key] = max(height[above.Key], n)
		if above.Parent == nil {
			break
		}
		above = raw.Issues[*above.Parent]
	}
	// Prefer the largest eligible subtree of the largest live priority. A target below it
	// is a cycle, and a target that carries no different priority would not test a move.
	for _, key := range keys {
		issue := raw.Issues[key]
		if !public[issue.Project] || issue.ClosedAt != nil || key == target.chainRoot || descendants[key] <= descendants[target.moving] {
			continue
		}
		if _, member := liveByIssue[key][target.priority]; !member {
			continue
		}
		for _, below := range keys {
			if below == key || !public[raw.Issues[below].Project] || depth[below]+1+height[key] > parentDepthCap {
				continue
			}
			var different bool
			for id := range liveByIssue[below] {
				if _, held := liveByIssue[key][id]; !held {
					different = true
					break
				}
			}
			if !different {
				continue
			}
			cycle := false
			for p := raw.Issues[below].Parent; p != nil; p = raw.Issues[*p].Parent {
				if *p == key {
					cycle = true
					break
				}
			}
			if !cycle {
				target.moving, target.newParent = key, below
				break
			}
		}
	}
	for _, role := range []struct{ name, key string }{
		{"unplaced in-flight leaf", target.unplaced}, {"open unclaimed member in progress", target.member},
		{"movable member subtree", target.moving}, {"unplaced subtree", target.subtree},
		{"member with a free number in another project", target.projectMove}, {"populated live priority", target.priority},
		{"chain root with an unstated live priority", target.chainRoot},
	} {
		if role.key == "" {
			t.Fatalf("fixture has no %s", role.name)
		}
	}
	return target
}

// priorityWorkCounts holds the counts independent of the wire version or read form.
type priorityWorkCounts struct {
	work     map[string]model.PriorityWork
	unplaced model.WorkUnderNoPriority
	parked   model.PriorityWorkParked
}

// expectedPriorityWork counts live membership and faults from raw issue facts and the Go walk.
// An issue in the parked fault can count under several priorities but counts only once overall.
func expectedPriorityWork(raw prioritytest.RawRows, members []prioritytest.Member, now time.Time) priorityWorkCounts {
	want := priorityWorkCounts{
		work:     make(map[string]model.PriorityWork),
		unplaced: model.WorkUnderNoPriority{ByProject: make(map[string]int)},
		parked:   model.PriorityWorkParked{ByPriority: make(map[string]int)},
	}
	for id, state := range raw.PriorityStates {
		if state != prioritystore.StateLive {
			continue
		}
		counts := make(map[string]int, len(model.IssueStatuses))
		for _, status := range model.IssueStatuses {
			counts[status] = 0
		}
		want.work[id] = model.PriorityWork{ByStatus: counts}
	}
	placed, parked := make(map[string]bool), make(map[string]bool)
	weekAgo := now.Add(-7 * 24 * time.Hour)
	for _, m := range members {
		work, live := want.work[m.PriorityID]
		if !live {
			continue
		}
		placed[m.IssueKey] = true
		if m.ClosedAt != nil {
			if !m.ClosedAt.Before(weekAgo) {
				work.ClosedLast7Days++
			}
		} else {
			work.ByStatus[m.Status]++
			if m.Claimed {
				work.Claimed++
			}
			work.OpenAsks += raw.OpenAsks[m.IssueKey]
			if m.Own && !m.Carried && slices.Contains(model.IssueStatusesParked, m.Status) {
				want.parked.ByPriority[m.PriorityID]++
				if !parked[m.IssueKey] {
					want.parked.Count++
					parked[m.IssueKey] = true
				}
			}
		}
		want.work[m.PriorityID] = work
	}
	for key, issue := range raw.Issues {
		if !placed[key] && issue.ClosedAt == nil && slices.Contains(model.IssueStatusesInFlight, issue.Status) {
			want.unplaced.Count++
			want.unplaced.ByProject[issue.Project]++
		}
	}
	return want
}

// comparePriorityWriteReads checks bytes and counts separately for all four GETs. The route
// owns the actual response; the frozen read supplies the expected bytes in its wire envelope.
func comparePriorityWriteReads(t *testing.T, handler http.Handler, frozen *server, want priorityWorkCounts) {
	t.Helper()
	bytesMatch, countsMatch := true, true
	for _, form := range []struct {
		path    string
		v2      bool
		summary bool
	}{
		{"/api/v1/priorities", false, false},
		{"/api/v1/priorities?summary=true", false, true},
		{"/api/v2/priorities?limit=200&include=fault_issues", true, false},
		{"/api/v2/priorities?limit=0", true, true},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, form.path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("GET %s: status=%d body=%.1000s", form.path, response.Code, response.Body.String())
			bytesMatch, countsMatch = false, false
			continue
		}
		base, live, err := frozen.mergeBaseReadPriorities(t.Context(), []string{}, form.summary)
		if err != nil {
			t.Errorf("frozen GET %s: %v", form.path, err)
			bytesMatch = false
		} else {
			encoded := httptest.NewRecorder()
			if form.v2 {
				WriteJSON(encoded, http.StatusOK, frozenPriorityWritePage(base, live, form.summary))
			} else {
				WriteJSON(encoded, http.StatusOK, base)
			}
			if got, expected := response.Body.Bytes(), encoded.Body.Bytes(); !bytes.Equal(got, expected) {
				t.Errorf("GET %s bytes differ from the frozen read: %s", form.path, firstJSONDifference(got, expected))
				bytesMatch = false
			}
		}
		if err := comparePriorityWriteCounts(response.Body.Bytes(), form.v2, form.summary, want); err != nil {
			t.Errorf("GET %s counts: %v", form.path, err)
			countsMatch = false
		}
	}
	if bytesMatch {
		t.Log("all four forms: bytes match the frozen read")
	}
	if countsMatch {
		t.Log("all four forms: counts match the Go computation")
	}
}

// frozenPriorityWritePage is the v2 wire envelope of the frozen result for the two tested forms.
func frozenPriorityWritePage(body model.Priorities, live int, summary bool) prioritiesV2 {
	answer := prioritiesV2{
		page:                page[model.PriorityRow]{Items: []model.PriorityRow{}, Total: live},
		WorkUnderNoPriority: workUnderNoPriorityV2{Count: body.WorkUnderNoPriority.Count},
		PriorityWorkParked:  priorityWorkParkedV2{Count: body.PriorityWorkParked.Count},
		Empty:               body.Empty,
	}
	if !summary {
		answer.Items = body.Priorities[:min(len(body.Priorities), 200)]
		answer.Limit = 200
		answer.WorkUnderNoPriority.ByProject = &body.WorkUnderNoPriority.ByProject
		answer.WorkUnderNoPriority.Issues = &body.WorkUnderNoPriority.Issues
		answer.PriorityWorkParked.ByPriority = &body.PriorityWorkParked.ByPriority
		answer.PriorityWorkParked.Issues = &body.PriorityWorkParked.Issues
	}
	return answer
}

// comparePriorityWriteCounts checks every count returned by a GET, including the fault
// subdivisions on the full forms and the number of live priorities in the v2 envelope.
func comparePriorityWriteCounts(body []byte, v2, summary bool, want priorityWorkCounts) error {
	var got struct {
		Priorities          []model.PriorityRow       `json:"priorities"`
		Items               []model.PriorityRow       `json:"items"`
		Total               int                       `json:"total"`
		WorkUnderNoPriority model.WorkUnderNoPriority `json:"work_under_no_priority"`
		PriorityWorkParked  model.PriorityWorkParked  `json:"priority_work_parked"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		return fmt.Errorf("decode the response: %w", err)
	}
	if got.WorkUnderNoPriority.Count != want.unplaced.Count || got.PriorityWorkParked.Count != want.parked.Count {
		return fmt.Errorf("unplaced=%d parked=%d, want unplaced=%d parked=%d", got.WorkUnderNoPriority.Count, got.PriorityWorkParked.Count, want.unplaced.Count, want.parked.Count)
	}
	if v2 && got.Total != len(want.work) {
		return fmt.Errorf("total=%d, want %d live priorities", got.Total, len(want.work))
	}
	if summary {
		return nil
	}
	if !maps.Equal(got.WorkUnderNoPriority.ByProject, want.unplaced.ByProject) || !maps.Equal(got.PriorityWorkParked.ByPriority, want.parked.ByPriority) {
		return fmt.Errorf("unplaced by project=%v and parked by priority=%v, want %v and %v",
			got.WorkUnderNoPriority.ByProject, got.PriorityWorkParked.ByPriority, want.unplaced.ByProject, want.parked.ByPriority)
	}
	items, count := got.Priorities, len(want.work)
	if v2 {
		items, count = got.Items, min(count, 200)
	}
	if len(items) != count {
		return fmt.Errorf("returned %d rows, want %d", len(items), count)
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		work, found := want.work[item.ID]
		if !found || seen[item.ID] {
			return fmt.Errorf("unexpected or repeated priority %q", item.ID)
		}
		seen[item.ID] = true
		a := item.Work
		if !maps.Equal(a.ByStatus, work.ByStatus) || a.Claimed != work.Claimed || a.OpenAsks != work.OpenAsks || a.ClosedLast7Days != work.ClosedLast7Days {
			return fmt.Errorf("%s: by_status=%v claimed=%d open_asks=%d closed_last_7_days=%d, want %v %d %d %d",
				item.ID, a.ByStatus, a.Claimed, a.OpenAsks, a.ClosedLast7Days, work.ByStatus, work.Claimed, work.OpenAsks, work.ClosedLast7Days)
		}
	}
	return nil
}
