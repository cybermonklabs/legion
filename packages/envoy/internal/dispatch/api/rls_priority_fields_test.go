package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestThePriorityFieldsReadKeepsTheViewersWalkAndThePublicAnswer holds both paths to their own rules.
// Public reads match the owner rig and keep the two-statement read. Other viewers use only their visible walk.
// A visible child whose priority comes only through a hidden ancestor is work under no priority.
func TestThePriorityFieldsReadKeepsTheViewersWalkAndThePublicAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob")
	trace := &speedTrace{}
	srv := newRLSServer(t, database, rlsServerConfig{requestTracer: trace})
	for _, key := range []string{"PUBA", "PRIV"} {
		srv.asOK(t, "alice", http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}, http.StatusCreated)
	}
	const priority = "record-goal"
	createTestPriority(t, srv.handler, map[string]any{"id": priority, "title": "The recorded goal"}, "alice")
	file := func(project, title, parent string) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		return createdIssue(t, title, srv.as(t, "alice", http.MethodPost, "/api/v1/issues", body)).Key
	}
	root := file("PRIV", "The private ancestor", "")
	file("PUBA", "Public work not in flight", "")
	child := file("PUBA", "Public child of the private ancestor", root)
	privateChild := file("PRIV", "Private child of the private ancestor", root)
	publicFault := file("PUBA", "Public work in flight under no priority", "")
	privateFault := file("PRIV", "Private work in flight under no priority", "")
	if got := []string{root, child, privateChild, publicFault, privateFault}; !slices.Equal(got, []string{"PRIV-1", "PUBA-2", "PRIV-2", "PUBA-3", "PRIV-3"}) {
		t.Fatalf("fixture keys=%v, want PRIV-1, PUBA-2, PRIV-2, PUBA-3, PRIV-3", got)
	}
	srv.asOK(t, "alice", http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"advances": []string{priority}}, http.StatusOK)
	for _, key := range []string{privateChild, publicFault, privateFault} {
		srv.asOK(t, "alice", http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "in_progress"}, http.StatusOK)
	}
	fillPriorityMembers(t, database)
	requirePriorityMembersRead(t, srv.served, true, true, "the public fields fixture")
	read := func(login, target, statement string) *httptest.ResponseRecorder {
		t.Helper()
		trace.take()
		request := httptest.NewRequestWithContext(context.WithValue(ctx, countedRead{}, true), http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", login)
		response := httptest.NewRecorder()
		srv.handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s reads %s: %d %s", login, target, response.Code, response.Body.String())
		}
		sent, _ := trace.takeRead()
		if len(sent) != 2 || sent[len(sent)-1].sql != statement {
			t.Fatalf("%s reads %s with %d statements, want the priorities list then the selected fields or walking statement", login, target, len(sent))
		}
		return response
	}

	// On the fast path the request role must answer the owner rig's bytes (storetest.RequestAsOwner).
	owner := newRLSServer(t, database, rlsServerConfig{asOwner: true})
	for _, project := range []string{"", "PUBA"} {
		for _, form := range []struct{ target, statement string }{
			{"/api/v1/priorities", priorityReadQuery},
			{"/api/v1/priorities?summary=true", prioritySummaryQuery},
		} {
			target := form.target
			if project != "" {
				separator := "?"
				if strings.Contains(target, "?") {
					separator = "&"
				}
				target += separator + "project=" + project
			}
			want := owner.asOK(t, "bob", http.MethodGet, target, nil, http.StatusOK)
			got := read("bob", target, form.statement)
			if !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
				t.Errorf("the public %s request-role answer differs from the owner answer:\ngot %s\nwant %s", target, got.Body.Bytes(), want.Body.Bytes())
			}
		}
	}

	makeRLSPrivate(t, database, srv.deps.Events, "PRIV")
	srv.asOK(t, "bob", http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}, http.StatusOK)
	publicDate := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	privateDate := publicDate.Add(time.Hour)
	if _, err := database.Pool.Exec(ctx, `update issues set last_event_at = case when project_key = 'PRIV' then $1::timestamptz else $2::timestamptz end,
		last_event_at_seq = last_seq where project_key in ('PUBA', 'PRIV')`, privateDate, publicDate); err != nil {
		t.Fatalf("set distinct newest-event dates for the visible and hidden projects: %v", err)
	}
	var storedMembers int
	if err := database.Pool.QueryRow(ctx, `select count(*) from priority_members where priority_id = $1`, priority).Scan(&storedMembers); err != nil || storedMembers != 3 {
		t.Fatalf("the owner stores %d member rows (%v), want the ancestor and its two children", storedMembers, err)
	}

	for _, login := range []string{"bob", "alice"} {
		viewer := personViewer(t, database, login)
		if viewer.ReadsEveryRow() || viewer.SeesProject("PRIV") != (login == "alice") {
			t.Fatalf("%s has the wrong private-project viewer: %+v", login, viewer)
		}
		for _, narrowed := range []bool{false, true} {
			for _, version := range []string{"v1", "v2"} {
				target := "/api/" + version + "/priorities"
				separator := "?"
				if version == "v2" {
					target += "?include=fault_issues"
					separator = "&"
				}
				if narrowed {
					target += separator + "project=PUBA"
				}
				response := read(login, target, priorityReadWalkQuery)
				answer := decodeBody[struct {
					displaymodel.Priorities
					Items []displaymodel.PriorityRow `json:"items"`
				}](t, response)
				if version == "v2" {
					answer.Priorities.Priorities = answer.Items
				}
				if len(answer.Priorities.Priorities) != 1 || answer.Priorities.Priorities[0].ID != priority {
					t.Fatalf("%s reads %s priorities=%v, want %s alone", login, target, answer.Priorities.Priorities, priority)
				}
				work := answer.Priorities.Priorities[0].Work
				wantFlight, wantTriage := 0, 0
				var wantDate *time.Time
				wantFaults := []string{child, publicFault}
				if login == "alice" {
					wantFlight, wantTriage, wantDate = 2, 1, &privateDate
					wantFaults = []string{privateFault, publicFault}
					if narrowed {
						wantFlight, wantTriage, wantDate = 1, 0, &publicDate
						wantFaults = []string{publicFault}
					}
				}
				if work.ByStatus["in_progress"] != wantFlight || work.ByStatus["triage"] != wantTriage {
					t.Errorf("%s reads %s: counts=%v, want in_progress=%d triage=%d", login, target, work.ByStatus, wantFlight, wantTriage)
				}
				for status, count := range work.ByStatus {
					if status != "in_progress" && status != "triage" && count != 0 {
						t.Errorf("%s reads %s: status %s=%d, want 0", login, target, status, count)
					}
				}
				if (work.NewestEventAt == nil) != (wantDate == nil) ||
					(work.NewestEventAt != nil && wantDate != nil && !work.NewestEventAt.Equal(*wantDate)) {
					t.Errorf("%s reads %s: newest=%v, want %v", login, target, work.NewestEventAt, wantDate)
				}
				var faults []string
				for _, issue := range answer.WorkUnderNoPriority.Issues {
					faults = append(faults, issue.Key)
				}
				slices.Sort(faults)
				slices.Sort(wantFaults)
				if answer.WorkUnderNoPriority.Count != len(wantFaults) || !slices.Equal(faults, wantFaults) {
					t.Errorf("%s reads %s: unplaced=%d %v, want %v", login, target, answer.WorkUnderNoPriority.Count, faults, wantFaults)
				}
				if login == "bob" && strings.Contains(response.Body.String(), "PRIV-") {
					t.Errorf("bob's %s answer names a hidden issue: %s", target, response.Body.String())
				}
			}
		}
	}
}
