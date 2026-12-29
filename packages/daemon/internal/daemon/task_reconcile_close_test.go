package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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

func TestAClosedTreeEndsTheSessionOfAReviewerWaitingForItsPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		starts int
	}{
		{name: "waiting reviewer"},
		{name: "started reviewer", starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const issue, project, task = custodyTestIssue, "LEGION", "review"
			const revision = 6
			const closeRevision, closeEvent = revision + 1, 1000 + revision + 1
			const base = "e7a6bac7c4d1c5dda7be69c9117095c5bdb70222"
			clock := microClock()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			root := record.Issue{Key: issue, Project: project, Tree: issue, Title: "Review",
				Repo: secondDeathRepo, GitHubRepo: secondDeathRepo, DefaultBranch: "main", Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Reviewing, Rank: "U", LastDispatchSeq: revision}
			putOutboxIssue(t, pool, records, root)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutSlot(ctx, tx, record.Slot{Issue: issue, Index: 0, AdmittedAt: clock.Now()})
			}); err != nil {
				t.Fatal(err)
			}
			st := outboxTreeStore(t, pool, issue)
			rig := newIssueRig(t)
			onTheClaimsStore(rig.sup, st, true)
			rig.sup.deps.Clock, rig.rt.Now = clock, clock.Now
			rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			take, err := st.ReserveTaskTake(ctx, issue, task, revision-1)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			worker, err := claim.AgentToken(rig.project, issue, "task-review")
			if err != nil {
				t.Fatal(err)
			}
			rig.conns.Register(worker, fake.NewConn())
			definition := dispatch.WorkflowTask{ID: task, Agent: "task-review", Role: "reviewer",
				Repository: root.Repo, PullRequest: secondDeathPull}
			board := &closingReviewBoard{
				confirmation: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: revision, reviewBase: base},
				snapshot: dispatch.WorkflowSnapshot{
					Issue: issue, Project: project, Revision: revision, Status: root.Status, Open: true, Labeled: true,
					Admission: dispatch.WorkflowAdmission{Eligible: true},
					Plan:      &dispatch.WorkflowPlan{ID: "review-plan", Tasks: []dispatch.WorkflowTask{definition}},
					Tasks: []dispatch.WorkflowTaskSlot{{ID: task, Key: task, Role: "reviewer", Attempt: custodyTestAttempt,
						TeamRun: take.TeamRun, LaunchReady: true, ReadinessRevision: revision}},
					Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, Task: task, TaskKey: task, Current: true,
						TeamProject: project, TeamRun: take.TeamRun, Definition: definition}},
					PullRequests: []dispatch.WorkflowPull{{Repository: root.Repo, Number: secondDeathPull, Head: secondDeathHead, State: "open"}},
				},
			}
			if tc.starts == 0 {
				board.launchErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Message: "review launch confirmation is unavailable"}
			}
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories,
				Linger: time.Hour, Clock: clock.Now}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, project, quietLogger())
			handlers := admit.Handlers(records, project, engine, admission)
			runner := &outbox{project: rig.project, dispatchProject: project, pool: pool, records: records, trees: st,
				supervisor: rig.sup, handlers: handlers, log: quietLogger(), now: clock.Now}
			work := &workflowRuntime{pool: pool, bootStore: st, records: records, dispatch: board, outbox: runner,
				dispatchProject: project, projectID: rig.project, engine: engine, log: quietLogger(), now: clock.Now}
			retried := make(chan error, 1)
			queue, err := newTaskIssueQueue(work, board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
				err := work.applyTaskSnapshot(ctx, snapshot, nil, nil)
				if hint.Reload && snapshot.Revision == closeRevision {
					retried <- err
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			queue.lifecycleHandlers = handlers
			start := intake.IssueHint{Issue: issue, Revision: revision, Reload: true}
			started := make(chan error, 1)
			if !queue.offer(ctx, start, func(err error) {
				queue.retryAfter(ctx, start)(err)
				started <- err
			}) {
				t.Fatal("the task issue queue refused the original reviewer launch")
			}
			if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the original reviewer launch",
				"the task issue queue must try the launch", started); !errors.Is(err, board.launchErr) {
				t.Fatalf("reconcile the original reviewer launch: %v, want %v", err, board.launchErr)
			}
			original, found, err := st.LatestTaskLaunch(ctx, issue, task, custodyTestAttempt)
			if err != nil || !found || original.Launch != 1 || original.Claim != worker || original.EndedAt != nil {
				t.Fatalf("original review launch = %+v, found %t, err %v", original, found, err)
			}
			spawns := rig.rt.CallsOf("Spawn")
			if len(spawns) != tc.starts || (original.ProcessLocator != nil) != (tc.starts == 1) ||
				(original.ProcessGeneration != 0) != (tc.starts == 1) {
				t.Fatalf("original review launch has %d spawns, generation %d and locator %v, want %d spawns",
					len(spawns), original.ProcessGeneration, original.ProcessLocator, tc.starts)
			}
			if tc.starts == 1 {
				m, unpin, found, err := rig.sup.MachineOf(ctx, worker)
				if err != nil || !found {
					t.Fatalf("read the started reviewer: found %t, err %v", found, err)
				}
				defer unpin()
				rig.sayReady(worker, m)
				if got := m.Claim(); got.State != supervise.StateReady || got.Locator == nil {
					t.Fatalf("the started reviewer is %s with locator %v, want a ready process", got.State, got.Locator)
				}
			}
			clock.advance(time.Second)
			closedAt := clock.Now()
			board.events = map[int64]json.RawMessage{closeEvent: issueEvent(issue, closeRevision, "issue.closed",
				dispatch.Actor{Kind: "user", ID: "operator"}, map[string]any{
					"key": issue, "status": "done", "title": root.Title, "rank": root.Rank, "resolved_repo": root.Repo,
					"labels": []string{"legion"}, "closed_at": closedAt,
				})}
			board.snapshot.Revision, board.snapshot.Open, board.snapshot.Status = closeRevision, false, "done"
			board.snapshot.Admission.Eligible, board.snapshot.Tasks[0].LaunchReady = false, false
			board.snapshot.Tasks[0].ClosedAt = &closedAt
			board.launchErr = nil
			if err := queue.reconcile(ctx, intake.IssueHint{Issue: issue, Revision: closeRevision, Event: closeEvent, Kind: "issue.closed"}); err != nil {
				t.Fatalf("reconcile the committed close: %v", err)
			}
			if closed := readIssue(t, pool, issue); closed == nil || closed.Phase != phase.Done || !closed.Lingers() {
				t.Fatalf("committed close left issue %+v, want done and lingering", closed)
			}
			clock.advance(time.Hour + time.Second)
			if drained, _ := runner.drain(ctx, issue, []record.OutboxKind{record.OutboxKindLingerClose, record.OutboxKindSupervise}); !drained {
				t.Fatal("the tree's linger and close rows did not drain")
			}
			if tc.starts == 0 {
				queue.retry(ctx)
				if err := testwait.ReceiveWithin(t, taskCutoverObservation, "reconciliation after the original launch retry",
					"the queued retry must read the committed close", retried); err != nil {
					t.Fatalf("retry the original reviewer launch: %v", err)
				}
				testwait.Eventually(t, "the original reviewer retry to settle", func() bool {
					queue.mu.Lock()
					defer queue.mu.Unlock()
					return queue.issues[issue] == nil && queue.retryReads[issue] == 0
				})
			}
			ended, found, err := st.LatestTaskLaunch(ctx, issue, task, custodyTestAttempt)
			if err != nil || !found || ended.TaskLaunch != original.TaskLaunch || ended.BindingID != original.BindingID || ended.EndedAt == nil {
				t.Fatalf("the closed tree did not retire the original review launch: got %+v, found %t, err %v", ended, found, err)
			}
			stored, found, err := st.ReadClaim(ctx, worker)
			if err != nil || !found || stored.State != supervise.StateQueued || stored.Locator != nil {
				t.Fatalf("closed reviewer = %s with locator %v, found %t, err %v, want queued with no process", stored.State, stored.Locator, found, err)
			}
			live, err := st.TreeLive(ctx, rig.project, issue)
			if cleanups := rig.rt.CallsOf("CleanupTree"); err != nil || live || len(cleanups) != 1 || cleanups[0].Tree != issue {
				t.Fatalf("closed tree live = %t, err %v, runtime cleanups = %+v, want one confirmed cleanup", live, err, cleanups)
			}
			if spawns, resumes := len(rig.rt.CallsOf("Spawn")), len(rig.rt.CallsOf("Resume")); spawns != tc.starts || resumes != 0 {
				t.Fatalf("the closed reviewer spawned %d and resumed %d times, want %d spawns and no resumes", spawns, resumes, tc.starts)
			}
			if original.ProcessLocator != nil {
				observed, err := rig.rt.Probe(ctx, *original.ProcessLocator)
				if err != nil || observed.Kind != runtime.Gone {
					t.Fatalf("the original review process is %s, err %v, want gone", observed.Kind, err)
				}
			}
		})
	}
}

type closingReviewBoard struct {
	nativeStopBoard
	dispatch.TaskIssueClient
	confirmation taskConfirmationTestClient
	snapshot     dispatch.WorkflowSnapshot
	launchErr    error
}

func (b *closingReviewBoard) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return b.snapshot, nil
}

func (b *closingReviewBoard) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := b.confirmation.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err != nil {
		return confirmed, err
	}
	return confirmed, b.launchErr
}
