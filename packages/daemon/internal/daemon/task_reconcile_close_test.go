package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	withMerger := func(s *dispatch.WorkflowSnapshot) {
		const merger = "generated/merger/1/code"
		s.Attempts[0].Delivered = true
		s.Tasks = append(s.Tasks, dispatch.WorkflowTaskSlot{
			ID: merger, Key: merger, Role: "merger", Serves: new("code"), Attempt: "attempt-merger", TeamRun: "team",
		})
		s.Attempts = append(s.Attempts, dispatch.WorkflowAttempt{
			ID: "attempt-merger", Task: merger, TaskKey: merger, Current: true, TeamRun: "team",
			Inputs:   []dispatch.WorkflowInput{{Attempt: "attempt-implementation"}},
			Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "original-merger"}},
		})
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
		{"current pass without required delivery", func(s *dispatch.WorkflowSnapshot) {
			s.Plan.Tasks[0].Merges = new(true)
		}},
		{"implicit merge with unresolved delivery", func(s *dispatch.WorkflowSnapshot) {
			s.Tasks[0].DeliveryReady = new(false)
			s.Attempts[0].Delivered = true
		}},
		{"check waiting", func(s *dispatch.WorkflowSnapshot) {
			s.Attempts[1].Decision, s.Attempts[1].PassStands = "waiting", false
		}},
		{"the confirmed merger still owes its report", withMerger},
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
	ready.Plan.Tasks[0].Merges = new(true)
	ready.Attempts[0].Delivered = true
	ready.Tasks[0].DeliveryReady = new(true)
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
	for i, completed := range []bool{true, false} {
		snapshot := settled()
		withMerger(&snapshot)
		snapshot.Revision = int64(17 + i)
		merger := &snapshot.Attempts[len(snapshot.Attempts)-1]
		if completed {
			merger.Report = &report.Receipt{ID: "merge-receipt", Status: report.Accepted}
		} else {
			merger.Launches[0].EndedAt = new(time.Now())
		}
		if err := read(snapshot, snapshot.Revision, http.StatusOK, ""); err != nil || len(requests()) != 7+i {
			t.Fatalf("completed=%t: close requests %+v, error %v, want closing to proceed", completed, requests(), err)
		}
	}

	released := settled()
	released.Revision = 19
	released.Plan.Tasks[0].Merges = new(true)
	released.Tasks[0].Attempt = ""
	released.Tasks[0].DeliveryReady = new(true)
	released.Attempts[0].Current = false
	released.Attempts[0].Delivered = true
	released.Attempts = append(released.Attempts, dispatch.WorkflowAttempt{
		ID: "different-old-result", Task: "implement", TaskKey: "code", Decision: "pass",
		Report: &report.Receipt{ID: "different-old-report", Status: report.Historical},
	})
	current := released
	current.Tasks = slices.Clone(released.Tasks)
	current.Attempts = append(slices.Clone(released.Attempts), dispatch.WorkflowAttempt{
		ID: "later-planner", Task: "implement", TaskKey: "code", Current: true,
	})
	current.Tasks[0].Attempt = "later-planner"
	if err := read(current, 19, http.StatusOK, ""); err != nil || len(requests()) != 8 {
		t.Fatalf("later task still holds custody: error %v, close requests %+v, want no new request", err, requests())
	}
	released.Revision = 20
	if err := read(released, 20, http.StatusOK, ""); err != nil || len(requests()) != 9 {
		t.Fatalf("released task with a selected delivered result: error %v, close requests %+v, want one new request", err, requests())
	}
}

func TestTheCloseReadARunnerHoldsWhenItsIssueLeavesEndsWithThatAttempt(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", "LEGION-208"
	const path = "/api/v2/issues/" + issue
	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{"transport outage", http.StatusServiceUnavailable, "UNAVAILABLE"},
		{"stale close decision", http.StatusConflict, dispatch.CloseRevisionStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []dispatch.CloseRequest
			snapshot := dispatch.WorkflowSnapshot{
				Issue: issue, Project: project, Revision: 10, Status: "in_progress", Open: true, Labeled: true,
				Plan: &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{{ID: "test", Role: "tester"}}},
				Tasks: []dispatch.WorkflowTaskSlot{
					{ID: "test", Key: "test", Role: "tester", Attempt: "attempt-test"},
				},
				Attempts: []dispatch.WorkflowAttempt{{
					ID: "attempt-test", Task: "test", TaskKey: "test", Current: true,
					Decision: "pass", PassStands: true, Report: &report.Receipt{ID: "test-result", Status: report.Accepted},
				}},
			}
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
					requests = append(requests, request)
					if len(requests) == 1 {
						snapshot.Status, snapshot.Revision = "backlog", 11
					}
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.code, "error": "close did not commit"})
				default:
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			st := openOutboxStore(t, isolatedOutboxPool(t))
			work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
				dispatchProject: project, log: quietLogger(), requestClose: client.RequestClose}
			queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
				return work.applyTaskSnapshot(ctx, current, client, nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			reconcile := func(revision int64) error {
				return queue.reconcile(t.Context(), intake.IssueHint{Issue: issue, Revision: revision, Reload: true})
			}
			if err := reconcile(10); (err != nil) != (tc.status == http.StatusServiceUnavailable) {
				t.Fatalf("reconcile revision 10 = %v after HTTP %d", err, tc.status)
			}
			for _, revision := range []int64{11, 10} {
				if err := reconcile(revision); err != nil {
					t.Errorf("after the park, reconcile hint at revision %d: %v", revision, err)
				}
			}
			current, err := client.WorkflowSnapshot(t.Context(), issue)
			if err != nil || current.Status != "backlog" || current.Revision != 11 {
				t.Errorf("issue after close refusal and replay = %s at revision %d, %v, want backlog at 11", current.Status, current.Revision, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(requests) != 1 || requests[0].ExpectedRevision != 10 || requests[0].RequestID == "" {
				t.Errorf("close requests = %+v, want only the in-flight request at revision 10", requests)
			}
		})
	}
}

func TestProtectedDeliveryCloseRetryLeavesTheIssueParked(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", "LEGION-208"
	const path = "/api/v2/issues/" + issue
	const readyRevision, originalStatusSeq int64 = 10, 9
	type closeRead struct {
		route    string
		status   string
		revision int64
	}
	for _, tc := range []struct {
		name           string
		initialStatus  string
		writes         []string
		legacy         bool
		stale          bool
		resumeOnRead   bool
		wantRetryReads []closeRead
		wantRequestAt  int64
		wantStatus     string
		wantRevision   int64
	}{
		{name: "still_in_progress", initialStatus: "in_progress", wantRequestAt: 10, wantStatus: "done", wantRevision: 11},
		{name: "active_revision_changed", initialStatus: "in_progress", writes: []string{""}, stale: true, wantRequestAt: 11, wantStatus: "done", wantRevision: 12},
		{name: "parked_during_first_attempt", initialStatus: "in_progress", writes: []string{"backlog"}, wantStatus: "backlog", wantRevision: 11},
		{name: "triaged_during_first_attempt", initialStatus: "in_progress", writes: []string{"triage"}, wantStatus: "triage", wantRevision: 11},
		{name: "triaged_before_typed_stale_reply", initialStatus: "in_progress", writes: []string{"triage"}, stale: true, wantStatus: "triage", wantRevision: 11},
		{name: "same_park_without_writes", initialStatus: "backlog", wantRequestAt: 10, wantStatus: "done", wantRevision: 11},
		{name: "same_park_after_comments", initialStatus: "backlog", writes: []string{"", ""}, wantRequestAt: 12, wantStatus: "done", wantRevision: 13},
		{name: "reparked_during_first_attempt", initialStatus: "backlog", writes: []string{"in_progress", "backlog"}, wantStatus: "backlog", wantRevision: 12},
		{name: "older_row_has_no_park_basis", initialStatus: "backlog", writes: []string{"in_progress", "backlog"}, legacy: true, wantStatus: "backlog", wantRevision: 12},
		{name: "repark_then_resume_between_reads", initialStatus: "backlog", writes: []string{"in_progress", "backlog"},
			resumeOnRead: true, wantStatus: "todo", wantRevision: 13,
			wantRetryReads: []closeRead{
				{route: path, status: "backlog", revision: 12},
				{route: path + "/workflow", status: "todo", revision: 13},
				{route: path, status: "todo", revision: 13},
			}},
		{name: "older_row_retries_same_park_without_writes", initialStatus: "backlog", legacy: true,
			wantRequestAt: 10, wantStatus: "done", wantRevision: 11,
			wantRetryReads: []closeRead{{route: path, status: "backlog", revision: 10}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			pool, records := st.Pool(), record.NewStore()
			clock := &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}
			person := dispatch.Actor{Kind: "user", ID: "operator"}
			remote := deliveredSnapshot(issue, func(s *dispatch.WorkflowSnapshot) {
				s.Revision, s.Status = readyRevision, tc.initialStatus
				s.People = &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
					Value: s.Status, IssueRevision: readyRevision,
					Changed: &dispatch.WorkflowPeopleSource{
						EventID: 79, Sequence: originalStatusSeq, At: clock.Now().Add(-time.Minute), Actor: person,
					},
				}}
			})
			write := func(status string) {
				remote.Revision++
				remote.People.Status.IssueRevision = remote.Revision
				if status != "" {
					remote.Status, remote.People.Status.Value = status, status
					actor := person
					if status == record.DoneStatus {
						actor = dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(project)}
					}
					remote.People.Status.Changed = &dispatch.WorkflowPeopleSource{
						EventID: 70 + remote.Revision, Sequence: remote.Revision, Actor: actor,
						At: clock.Now().Add(time.Duration(remote.Revision-readyRevision) * time.Microsecond),
					}
				}
			}
			const title, rank = "Protected delivery", "U"
			repo := remote.PullRequests[0].Repository
			putOutboxIssue(t, pool, records, record.Issue{
				Key: issue, Project: project, Tree: issue, Title: title, Rank: rank, Repo: repo, GitHubRepo: repo,
				DefaultBranch: "main", Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: originalStatusSeq - 1,
				Phase: phase.Verifying, Generation: 1,
			})

			var mu sync.Mutex
			var requests []dispatch.CloseRequest
			var retryReads []closeRead
			var readingRetry bool
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.Method == http.MethodGet && req.URL.Path == path+"/workflow":
					if readingRetry {
						retryReads = append(retryReads, closeRead{route: req.URL.Path, status: remote.Status, revision: remote.Revision})
					}
					_ = json.NewEncoder(w).Encode(remote)
				case req.Method == http.MethodGet && req.URL.Path == path:
					_ = json.NewEncoder(w).Encode(map[string]any{
						"key": issue, "project": project, "status": remote.Status, "last_seq": remote.Revision,
						"title": title, "rank": rank, "resolved_repo": repo, "labels": []string{"legion"},
					})
					if readingRetry {
						retryReads = append(retryReads, closeRead{route: req.URL.Path, status: remote.Status, revision: remote.Revision})
						if tc.resumeOnRead && len(retryReads) == 1 && remote.Status == "backlog" && remote.Revision == 12 {
							write("todo")
						}
					}
				case req.Method == http.MethodPost && req.URL.Path == path+"/close":
					var request dispatch.CloseRequest
					if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
						t.Errorf("read the close request: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					requests = append(requests, request)
					if len(requests) == 1 {
						for _, status := range tc.writes {
							write(status)
						}
						var leased bool
						err := pool.QueryRow(req.Context(), `select lease_token <> '' from outbox
							where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = 'close'`, issue).Scan(&leased)
						if err != nil || !leased {
							t.Errorf("during the first close request, status %s at revision %d: close row leased = %t, error %v", remote.Status, remote.Revision, leased, err)
						}
						if !tc.stale {
							w.WriteHeader(http.StatusServiceUnavailable)
							_ = json.NewEncoder(w).Encode(map[string]string{"code": "UNAVAILABLE", "error": "close did not commit"})
							return
						}
					}
					if request.ExpectedRevision != remote.Revision {
						w.WriteHeader(http.StatusConflict)
						_ = json.NewEncoder(w).Encode(map[string]string{"code": dispatch.CloseRevisionStale, "error": "the issue revision changed"})
						return
					}
					write(record.DoneStatus)
					remote.Open = false
					_ = json.NewEncoder(w).Encode(dispatch.CloseRecord{Issue: issue, RequestID: request.RequestID,
						ExpectedRevision: request.ExpectedRevision, Outcome: closedOutcome, Revision: remote.Revision})
				default:
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			listener, err := testport.ListenLoopback()
			if err != nil {
				t.Fatal(err)
			}
			if err := server.Listener.Close(); err != nil {
				_ = listener.Close()
				t.Fatal(err)
			}
			server.Listener = listener
			server.Start()
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
			closeRequests := func() []dispatch.CloseRequest {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(requests)
			}

			log := quietLogger()
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Clock: clock.Now}, log, workflowtest.Core)
			work := &workflowRuntime{pool: pool, bootStore: st, records: records, engine: engine,
				dispatch: client, dispatchProject: project, log: log, now: clock.Now, requestClose: client.RequestClose}
			ctx := testwait.Context(t)
			initial, err := client.WorkflowSnapshot(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			if err := work.applyTaskSnapshot(ctx, initial, client, nil); err != nil {
				t.Fatalf("apply the protected delivery snapshot: %v", err)
			}
			if got := closeRequests(); len(got) != 0 {
				t.Fatalf("close requests before running the outbox = %+v, want none", got)
			}
			wantsOneCloseRow(t, pool, issue, tc.initialStatus)
			var rowID int64
			if err := pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'dispatch_status'`, issue).Scan(&rowID); err != nil {
				t.Fatal(err)
			}
			readMergeObservation := func() time.Time {
				t.Helper()
				var firstSeen time.Time
				pull := initial.PullRequests[0]
				if err := pool.QueryRow(ctx, `select first_recorded_at from flow_merge_observations
					where project = $1 and issue = $2 and repo = lower($3) and number = $4`,
					project, issue, pull.Repository, pull.Number).Scan(&firstSeen); err != nil {
					t.Fatalf("read the original protected merge observation: %v", err)
				}
				return firstSeen
			}
			var firstSeen time.Time
			if tc.resumeOnRead {
				firstSeen = readMergeObservation()
				if !firstSeen.Equal(clock.Now()) {
					t.Fatalf("protected merge was first recorded at %v, want %v from the original delivered snapshot", firstSeen, clock.Now())
				}
			}
			runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: project,
				requestClose: client.RequestClose, now: clock.Now, clock: clock, log: log}
			kinds := []record.OutboxKind{record.OutboxKindDispatchStatus}
			if drained, _ := runner.drain(ctx, issue, kinds); !drained {
				t.Fatal("run the first queued close attempt")
			}
			first := closeRequests()
			if len(first) == 0 || first[0].ExpectedRevision != readyRevision || first[0].RequestID == "" {
				t.Fatalf("first close requests = %+v, want a request at revision %d with a request ID", first, readyRevision)
			}
			if !tc.stale {
				if len(first) != 1 {
					t.Fatalf("close requests after HTTP 503 = %+v, want a retry from the outbox on its next run", first)
				}
				retry := rowStateOf(t, pool, rowID)
				if retry.attempts != 1 || retry.leaseToken != "" || !retry.nextAt.After(clock.Now()) {
					t.Fatalf("close row %d after HTTP 503 = %+v, want one failed attempt, an unheld lease and a later retry", rowID, retry)
				}
				if tc.legacy {
					var hasRevision bool
					var observedStatus string
					var generation int64
					err := pool.QueryRow(ctx, `update outbox set payload = payload - 'closeObservedRevision'
						where id = $1 and (payload->>'closeObservedRevision')::bigint = $2
						returning payload ? 'closeObservedRevision', payload->>'observedStatus', (payload->>'closeGeneration')::bigint`,
						rowID, readyRevision).Scan(&hasRevision, &observedStatus, &generation)
					if err != nil || hasRevision || observedStatus != tc.initialStatus || generation != 1 {
						t.Fatalf("restore the previously deployed close payload on row %d: has revision %t, observed %q, generation %d, error %v",
							rowID, hasRevision, observedStatus, generation, err)
					}
				}
				clock.advance(retry.nextAt.Sub(clock.Now()))
				mu.Lock()
				readingRetry = len(tc.wantRetryReads) != 0
				mu.Unlock()
				if drained, _ := runner.drain(ctx, issue, kinds); !drained {
					t.Fatal("run the queued close retry")
				}
				mu.Lock()
				readingRetry = false
				reads := slices.Clone(retryReads)
				mu.Unlock()
				if len(tc.wantRetryReads) != 0 {
					if len(reads) < len(tc.wantRetryReads) || !slices.Equal(reads[:len(tc.wantRetryReads)], tc.wantRetryReads) {
						t.Errorf("queued close retry read %+v, want it to start with %+v", reads, tc.wantRetryReads)
					}
					t.Logf("queued close retry read %+v", reads)
				}
			}
			current, err := client.WorkflowSnapshot(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			got := closeRequests()
			switch tc.wantRequestAt {
			case 0:
				if !slices.Equal(got, first[:1]) {
					t.Errorf("close requests = %+v, want only the in-flight request at revision %d", got, readyRevision)
				}
			case readyRevision:
				if !slices.Equal(got, []dispatch.CloseRequest{first[0], first[0]}) {
					t.Errorf("close requests = %+v, want the same revision-%d request twice", got, readyRevision)
				}
			default:
				if len(got) != 2 || got[1].ExpectedRevision != tc.wantRequestAt || got[1].RequestID == "" || got[1].RequestID == first[0].RequestID {
					t.Errorf("close requests = %+v, want one new request at revision %d after the first", got, tc.wantRequestAt)
				}
			}
			wantOpen := tc.wantStatus != "done"
			if current.Status != tc.wantStatus || current.Revision != tc.wantRevision || current.Open != wantOpen {
				t.Errorf("after the queued retry the issue is %s at revision %d, open %t, want %s at %d, open %t",
					current.Status, current.Revision, current.Open, tc.wantStatus, tc.wantRevision, wantOpen)
			}
			if tc.resumeOnRead {
				if !reflect.DeepEqual(current.PullRequests, initial.PullRequests) || !reflect.DeepEqual(current.Tasks, initial.Tasks) ||
					!reflect.DeepEqual(current.Attempts, initial.Attempts) || !reflect.DeepEqual(current.Checks, initial.Checks) {
					t.Error("the original protected pull, task slots, delivered and passing attempts, and current checks must still stand after resume")
				}
				if after := readMergeObservation(); !after.Equal(firstSeen) {
					t.Errorf("protected merge was first recorded at %v after resume, want the original observation at %v", after, firstSeen)
				}
			}
			if rows := statusRowsOf(t, pool, issue); rows != 0 {
				t.Errorf("status rows after running the queued retry = %d, want none", rows)
			}
		})
	}
}

type twoMergeRetroSpecs struct {
	outboxSpecs
	head string
}

func (s twoMergeRetroSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{ReviewHead: s.head}, nil
}

func TestVerifiedTaskCloseKeepsOnlyItsLiveNativeRetro(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*dispatch.WorkflowLaunch, time.Time)
		cancelled bool
		keeps     bool
	}{
		{name: "the bound session", keeps: true},
		{name: "another session", change: func(l *dispatch.WorkflowLaunch, _ time.Time) { l.Session = "ses-other" }},
		{name: "an ended launch", change: func(l *dispatch.WorkflowLaunch, now time.Time) { l.EndedAt = &now }},
		{name: "a replaced launch", change: func(l *dispatch.WorkflowLaunch, _ time.Time) { l.Retired = true }},
		{name: "an explicitly cancelled retro", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const issue, project, task = custodyTestIssue, "LEGION", "generated/retro/1/default/build"
			const revision, eventID = 10, 12
			const rightHead = "e7a6bac7c4d1c5dda7be69c9117095c5bdb70222"
			now := time.Now().UTC().Truncate(time.Microsecond)
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := record.Issue{Key: issue, Project: project, Tree: issue, Title: "Build",
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Implementing, Rank: "U", LastDispatchSeq: 1}
			putOutboxIssue(t, pool, records, root)
			st := openOutboxStore(t, pool)
			rig := newIssueRig(t)
			onTheClaimsStore(rig.sup, st, true)
			rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			rig.sup.deps.Specs = twoMergeRetroSpecs{head: rightHead}
			rig.sup.deps.RoleCommits = func(_ context.Context, _ string, role claim.Role) (bool, error) {
				return role != claim.RoleRetro, nil
			}
			life, err := st.OpenTreeLifecycle(ctx, rig.project, issue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			take, err := st.ReserveTaskTake(ctx, issue, task, revision-1)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			boot := func(agent claim.Agent, role claim.Role) (claim.Token, *supervise.Machine) {
				t.Helper()
				token, err := claim.AgentToken(rig.project, issue, agent)
				if err != nil {
					t.Fatal(err)
				}
				m, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: token, Project: rig.project,
					Issue: issue, Tree: issue, TreeEpoch: life.Epoch, Role: role, State: supervise.StateQueued})
				if err != nil {
					t.Fatal(err)
				}
				rig.conns.Register(token, fake.NewConn())
				if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
					t.Fatal(err)
				}
				rig.sayReady(token, m)
				return token, m
			}
			worker, retro := boot("task-retro", claim.RoleRetro)
			_, other := boot("task-other", claim.RoleTester)
			key := claim.TaskLaunch{Issue: issue, Task: task, Attempt: custodyTestAttempt, Launch: 1}
			launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			c := retro.Claim()
			if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskSession(ctx, launch, c.Session); err != nil {
				t.Fatal(err)
			}
			if err := retro.Handle(ctx, supervise.RequestDeliver{Claim: worker, ID: launch.BindingID, Task: "Write the retro.",
				PlanTask: task, TaskLaunch: &key, TaskLaunchProof: launch.TaskLaunchProof}); err != nil {
				t.Fatal(err)
			}
			if err := retro.Handle(ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: launch.BindingID}); err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the retro's turn to be recorded", retro.Wait)
			if got := retro.Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != launch.BindingID {
				t.Fatalf("before close the retro has state %s and delivery %+v, want its bound turn", got.State, got.Pending)
			}

			shown := dispatch.WorkflowLaunch{Number: 1, Session: c.Session, Agent: "task-retro"}
			if tc.change != nil {
				tc.change(&shown, now)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: project, Revision: revision, Status: "done", Labeled: true,
				Tasks: []dispatch.WorkflowTaskSlot{{ID: task, Key: task, Role: "retro", Serves: new("default/build"),
					Attempt: custodyTestAttempt, TeamRun: take.TeamRun, LaunchReady: true, Cancelled: tc.cancelled}},
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, Task: task, TaskKey: task, Current: true,
					TeamProject: project, TeamRun: take.TeamRun, Launches: []dispatch.WorkflowLaunch{shown},
					Definition: dispatch.WorkflowTask{ID: task, BlockID: task, Role: "retro"}}},
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+issue+"/workflow":
					_ = json.NewEncoder(w).Encode(snapshot)
				case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+issue+"/events" && req.URL.Query().Get("ids") == "12":
					_ = json.NewEncoder(w).Encode([]map[string]any{{"id": eventID, "seq": revision, "type": "issue.closed",
						"issue_key": issue, "project": project, "created_at": now,
						"actor": map[string]any{"kind": "session", "id": dispatch.DaemonSession(project)},
						"payload": map[string]any{"key": issue, "status": "done", "title": root.Title, "rank": root.Rank,
							"labels": []string{"legion"}, "resolved_repo": root.Repo, "closed_at": now,
							"close": map[string]string{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}}}})
				default:
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, project, quietLogger())
			work := &workflowRuntime{pool: pool, bootStore: st, records: records, dispatch: client, dispatchProject: project, log: quietLogger()}
			queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			queue.lifecycleHandlers = admit.Handlers(records, project, engine, admission)
			if err := queue.reconcile(ctx, intake.IssueHint{Issue: issue, Revision: revision, Event: eventID, Kind: "issue.closed"}); err != nil {
				t.Fatalf("apply the verified close: %v", err)
			}
			closed, err := store.ReadOnly(ctx, pool, "the verified close", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
				return records.Issue(ctx, tx, issue)
			})
			if err != nil || closed == nil || !closed.VerifiedClosedRoot() || !closed.ClosedOnChecksAt.Equal(now) ||
				closed.Phase != phase.Done || !closed.Lingers() {
				t.Fatalf("verified close with an unreported retro left issue %+v, error %v", closed, err)
			}

			var suspends int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'issue_suspend'`, issue).Scan(&suspends); err != nil {
				t.Fatal(err)
			}
			if (suspends == 0) != tc.keeps {
				t.Fatalf("issue suspension rows = %d, keep retro = %t", suspends, tc.keeps)
			}
			rows, err := pool.Query(ctx, `select id, payload from outbox where issue = $1
				and kind = 'supervise' and payload->>'op' = 'end_session' order by id`, issue)
			if err != nil {
				t.Fatal(err)
			}
			stops, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
				stop := record.OutboxRow{Issue: issue, Kind: record.OutboxKindSupervise}
				err := row.Scan(&stop.ID, &stop.Payload)
				return stop, err
			})
			if err != nil {
				t.Fatal(err)
			}
			runner := &outbox{project: rig.project, dispatchProject: project, pool: pool, records: records,
				trees: st, supervisor: rig.sup, log: quietLogger(), now: time.Now}
			for _, stop := range stops {
				if err := runner.execute(ctx, stop); err != nil {
					t.Fatalf("apply the close's stop row %d: %v", stop.ID, err)
				}
			}
			if got := other.Claim().State; got != supervise.StateQueued {
				t.Fatalf("the other worker is %s after close, want its session stopped", got)
			}
			got := retro.Claim()
			if tc.keeps {
				if got.State != supervise.StateWorking || got.Session != c.Session || got.Pending == nil || got.Pending.ID != launch.BindingID {
					t.Fatalf("the held retro lost its bound turn after verified close: state %s, session %s, delivery %+v", got.State, got.Session, got.Pending)
				}
				if got.ReviewLaunchHead != rightHead || got.ReviewLaunchGeneration != got.Generation {
					t.Fatalf("right retro launched at %s/%d, want %s/%d", got.ReviewLaunchHead, got.ReviewLaunchGeneration, rightHead, got.Generation)
				}
				if held, err := st.TaskProcessHeld(ctx, got); err != nil || !held {
					t.Fatalf("the original retro launch must still hold its process after verified close: %t, %v", held, err)
				}
			} else if got.State != supervise.StateQueued || !got.EndedWork.Turn {
				t.Fatalf("the stale retro still has its turn after verified close: state %s, ended work %+v", got.State, got.EndedWork)
			}
		})
	}
}
