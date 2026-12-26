package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestSettledTaskSnapshotRequestsItsVerifiedClose(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", "LEGION-208"
	const path = "/api/v2/issues/" + issue
	settled := func() dispatch.WorkflowSnapshot {
		return dispatch.WorkflowSnapshot{
			Issue: issue, Project: project, Revision: 10, Status: "in_progress", Open: true, Labeled: true,
			Plan: &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{
				{ID: "implement", Role: "implementer"}, {ID: "test", Role: "tester"}, {ID: "retro", Role: "retro"},
				{ID: "cancelled", Role: "reviewer"},
			}},
			Tasks: []dispatch.WorkflowTaskSlot{
				{ID: "implement", Key: "code", Role: "implementer", Attempt: "attempt-implementation"},
				{ID: "test", Key: "test", Role: "tester", Attempt: "attempt-test"},
				{ID: "retro", Key: "retro", Role: "retro", Attempt: "attempt-retro"},
				{ID: "cancelled", Key: "cancelled", Role: "reviewer", Cancelled: true},
			},
			Attempts: []dispatch.WorkflowAttempt{
				{ID: "attempt-implementation", Task: "implement", TaskKey: "code", Current: true,
					Decision: "pass", PassStands: true, Report: &report.Receipt{ID: "implementation-result", Status: report.Applied}},
				{ID: "attempt-test", Task: "test", TaskKey: "test", Current: true,
					Decision: "pass", PassStands: true, Report: &report.Receipt{ID: "test-result", Status: report.Accepted}},
				{ID: "attempt-retro", Task: "retro", TaskKey: "retro", Current: true},
			},
			People: &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{
				{TaskKey: new("retro"), Attempt: new("attempt-retro"), Current: true},
				{TaskKey: new("test"), Attempt: new("superseded-test-attempt"), Current: true},
				{TaskKey: new("test"), Attempt: new("attempt-test"), Current: true, AcknowledgedEventID: new(int64(6))},
			}},
		}
	}

	var mu sync.Mutex
	snapshot := settled()
	var closeRequests []dispatch.CloseRequest
	closeStatus, closeCode := http.StatusOK, ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && req.URL.Path == path+"/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case req.Method == http.MethodPost && req.URL.Path == path+"/close":
			var request dispatch.CloseRequest
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
				t.Errorf("read the close request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			closeRequests = append(closeRequests, request)
			w.WriteHeader(closeStatus)
			if closeStatus == http.StatusOK {
				_ = json.NewEncoder(w).Encode(dispatch.CloseRecord{Issue: issue, RequestID: request.RequestID,
					ExpectedRevision: request.ExpectedRevision, Outcome: "closed", Revision: request.ExpectedRevision + 1})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]string{"code": closeCode, "error": "Dispatch fixture refusal"})
			}
		default:
			t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	st := openOutboxStore(t, isolatedOutboxPool(t))
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: project,
		log: quietLogger(), requestClose: client.RequestClose}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return work.applyTaskSnapshot(ctx, current, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	read := func(current dispatch.WorkflowSnapshot, revision int64, status int, code string) error {
		mu.Lock()
		snapshot, closeStatus, closeCode = current, status, code
		mu.Unlock()
		return queue.reconcile(t.Context(), intake.IssueHint{Issue: issue, Revision: revision, Reload: true})
	}
	requests := func() []dispatch.CloseRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]dispatch.CloseRequest(nil), closeRequests...)
	}
	for _, tc := range []struct {
		name   string
		change func(*dispatch.WorkflowSnapshot)
	}{
		{"unselected", func(s *dispatch.WorkflowSnapshot) { s.Plan = nil }},
		{"empty plan", func(s *dispatch.WorkflowSnapshot) { s.Plan.Tasks = nil }},
		{"bare empty owner plan", func(s *dispatch.WorkflowSnapshot) {
			s.Plan = &dispatch.WorkflowPlan{ID: "owner-plan", Source: "owner", Tasks: []dispatch.WorkflowTask{}}
			s.Tasks = nil
		}},
		{"only cancelled work", func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].Cancelled, s.Tasks[1].Cancelled = true, true }},
		{"unstarted", func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].Attempt = "" }},
		{"active", func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Report, s.Attempts[0].PassStands = nil, false }},
		{"check waiting", func(s *dispatch.WorkflowSnapshot) {
			s.Attempts[1].Decision, s.Attempts[1].PassStands = "waiting", false
		}},
		{"current task wait unresolved", func(s *dispatch.WorkflowSnapshot) {
			s.People.Waits = append(s.People.Waits, dispatch.WorkflowWait{TaskKey: new("test"), Attempt: new("attempt-test"), Current: true})
		}},
		{"bound child still active", func(s *dispatch.WorkflowSnapshot) {
			s.Tasks[0].Child = &dispatch.WorkflowIssueState{Issue: "LEGION-209", Status: "in_progress", Open: true}
		}},
		{"not the current attempt", func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Current = false }},
		{"missing selected slot", func(s *dispatch.WorkflowSnapshot) { s.Tasks = s.Tasks[1:] }},
	} {
		current := settled()
		tc.change(&current)
		if err := read(current, 10, http.StatusOK, ""); err != nil || len(requests()) != 0 {
			t.Fatalf("%s: error %v, close requests %+v, want no close request", tc.name, err, requests())
		}
	}
	if err := read(settled(), 11, http.StatusOK, ""); err == nil || len(requests()) != 0 {
		t.Fatalf("stale snapshot: error %v, close requests %+v, want the worker to wait for revision 11", err, requests())
	}

	if err := read(settled(), 10, http.StatusServiceUnavailable, "UNAVAILABLE"); err == nil || len(requests()) != 1 {
		t.Fatalf("settled revision during outage: error %v, close requests %+v, want one request and a retry", err, requests())
	}
	if err := read(settled(), 10, http.StatusConflict, dispatch.CloseRevisionStale); err != nil {
		t.Fatalf("Dispatch's recorded stale refusal should settle this read: %v", err)
	}
	lostStanding := settled()
	lostStanding.Revision = 11
	lostStanding.Attempts[1].PassStands = false
	if err := read(lostStanding, 11, http.StatusOK, ""); err != nil || len(requests()) != 2 {
		t.Fatalf("after required standing was lost: error %v, close requests %+v, want no new request", err, requests())
	}
	ready := settled()
	ready.Revision = 12
	if err := read(ready, 12, http.StatusConflict, "CLOSE_CHILD_OPEN"); err != nil {
		t.Fatalf("Dispatch's recorded refusal should settle this read: %v", err)
	}
	ready.Revision = 13
	ready.Tasks[0].Child = &dispatch.WorkflowIssueState{Issue: "LEGION-209", Status: "done"}
	ready.Tasks[0].Attempt = ""
	ready.Tasks[0].Ready = true
	if err := read(ready, 13, http.StatusOK, ""); err != nil {
		t.Fatalf("Dispatch could not close when the next revision was settled: %v", err)
	}
	ready.Status, ready.Open, ready.Revision = "done", false, 14
	if err := read(ready, 14, http.StatusOK, ""); err != nil {
		t.Fatalf("read Dispatch's committed close: %v", err)
	}
	got := requests()
	if len(got) != 4 || got[0].ExpectedRevision != 10 || got[0] != got[1] || got[2].ExpectedRevision != 12 || got[3].ExpectedRevision != 13 ||
		got[0].RequestID == got[2].RequestID || got[2].RequestID == got[3].RequestID || got[0].RequestID == got[3].RequestID {
		t.Fatalf("close requests %+v, want a stable retry at 10 and new IDs at 12 and 13", got)
	}
	for _, request := range got {
		if _, err := uuid.Parse(request.RequestID); err != nil {
			t.Fatalf("close request has invalid ID %q: %v", request.RequestID, err)
		}
	}
	cancelled := settled()
	cancelled.Plan = &dispatch.WorkflowPlan{ID: "owner-plan", Source: "owner", ArtifactID: new("plan-document"),
		Version: new(2), Tasks: []dispatch.WorkflowTask{}}
	cancelled.Tasks = []dispatch.WorkflowTaskSlot{
		{ID: "implement", Key: "code", Cancelled: true, CancelReason: new("the protected delivery stands")},
		{ID: "test", Key: "test", Cancelled: true, CancelReason: new("agreed checks are still required")},
	}
	cancelled.Attempts = nil
	cancelled.Revision = 15
	if err := read(cancelled, 15, http.StatusConflict, "CLOSE_CHECK_PENDING"); err != nil || len(requests()) != 5 {
		t.Fatalf("all tasks cancelled with an agreed pending check: error %v, close requests %+v, want Dispatch to reconsider", err, requests())
	}
	cancelled.Revision = 16
	if err := read(cancelled, 16, http.StatusOK, ""); err != nil {
		t.Fatal(err)
	}
	got = requests()
	if len(got) != 6 || got[4].ExpectedRevision != 15 || got[5].ExpectedRevision != 16 || got[4].RequestID == got[5].RequestID {
		t.Fatalf("close requests after all tasks were cancelled = %+v, want one at each of the new evidence revisions", got)
	}
}
