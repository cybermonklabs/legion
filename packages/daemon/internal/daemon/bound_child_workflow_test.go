package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestAParentStartsNoWorkerForATaskBoundToItsChild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const child, bound, local = "LEGION-210", "delegated", "local"
	const localAttempt, proxyAttempt = "3f0f5bd8-4b55-4a43-9f0e-5a1d1f2c7e61", "9d3c2b1a-7e6f-4d5c-8b9a-0f1e2d3c4b5a"
	const path = "/api/v2/issues/" + custodyTestIssue
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.EnsureAdmittedTaskTeamRun(ctx, "LEGION", custodyTestIssue)
	if err != nil {
		t.Fatal(err)
	}
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var takes, launches, proxied []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch call := req.Method + " " + req.URL.Path; call {
		case "GET /api/v2/openapi":
			writeOutsideTaskTestJSON(t, w, json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
		case "POST " + path + "/tasks/" + local + "/take":
			takes = append(takes, call)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: local, TeamRun: team, Attempt: localAttempt})
		case "PUT " + path + "/runs/" + localAttempt + "/launches/1":
			launches = append(launches, call)
			writeOutsideTaskTestJSON(t, w, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute,
				Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue}})
		case "POST " + path + "/tasks/" + bound + "/take", "PUT " + path + "/runs/" + proxyAttempt + "/launches/1":
			proxied = append(proxied, call)
			w.WriteHeader(http.StatusConflict)
		default:
			t.Errorf("unexpected Dispatch request %s", call)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	delegated := dispatch.WorkflowTask{ID: bound, Role: "implementer", ChildIssue: child, Needs: []string{}, Merges: new(false)}
	work := dispatch.WorkflowTask{ID: local, Role: "reviewer", Agent: "local-worker", Needs: []string{}}
	running := &dispatch.WorkflowIssueState{Issue: child, Status: "in_progress", Open: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Revision: 6, Status: "in_progress", Open: true, Labeled: true,
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan:      &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{delegated, work}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: bound, Key: bound, Role: "implementer", ReadinessRevision: 6, Ready: true, Child: running},
			{ID: local, Key: local, Role: "reviewer", ReadinessRevision: 6, Ready: true},
		},
	}
	readTwice := func(stage string) (taken, launched, asked []string) {
		t.Helper()
		for range 2 {
			if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
				t.Fatalf("%s: %v", stage, err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(takes), slices.Clone(launches), slices.Clone(proxied)
	}
	if taken, _, asked := readTwice("both tasks read ready"); len(taken) != 1 || len(asked) != 0 {
		t.Fatalf("after two reads with both tasks ready, the daemon took %v and asked for the task bound to %s: %v; want the local task taken once and nothing asked for the bound one",
			taken, child, asked)
	}

	snapshot.Revision = 7
	snapshot.Tasks = []dispatch.WorkflowTaskSlot{
		{ID: bound, Key: bound, Role: "implementer", TeamRun: team, Attempt: proxyAttempt, ReadinessRevision: 7, LaunchReady: true, Child: running},
		{ID: local, Key: local, Role: "reviewer", TeamRun: team, Attempt: localAttempt, ReadinessRevision: 7, LaunchReady: true},
	}
	snapshot.Attempts = []dispatch.WorkflowAttempt{
		{ID: proxyAttempt, Task: bound, TaskKey: bound, TeamRun: team, Current: true, Definition: delegated},
		{ID: localAttempt, Task: local, TaskKey: local, TeamRun: team, Current: true, Definition: work},
	}
	_, launched, asked := readTwice("both attempts read ready to launch")
	spawns := r.rt.CallsOf("Spawn")
	if len(launched) == 0 || len(asked) != 0 || len(spawns) != 1 || spawns[0].Spec.Role != claim.RoleReviewer {
		t.Fatalf("after two reads with both attempts ready to launch, the daemon confirmed %v, asked %v for the task bound to %s and spawned %+v; want the local reviewer alone",
			launched, asked, child, spawns)
	}
}

func TestTheRequiredPassClosesTheBoundChildOnce(t *testing.T) {
	t.Parallel()
	const project, parent, child = "LEGION", "LEGION-208", "LEGION-209"
	const path = "/api/v2/issues/" + child
	const check, merge = "c-after-merge", "3e46e00000000000000000000000000000000041"
	const passEvent, passSeq = 9008, 8
	task := dispatch.WorkflowTask{ID: "work", Role: "implementer", Needs: []string{}, Merges: new(false)}
	var mu sync.Mutex
	snapshot := dispatch.WorkflowSnapshot{
		Issue: child, Project: project, Revision: 7, Status: "in_progress", Open: true,
		Parent: &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "delegated"},
		Plan:   &dispatch.WorkflowPlan{ID: "child-plan", Tasks: []dispatch.WorkflowTask{task}},
		Tasks:  []dispatch.WorkflowTaskSlot{{ID: "work", Key: "work", Role: "implementer", Attempt: "attempt-work", DeliveryReady: new(true)}},
		Attempts: []dispatch.WorkflowAttempt{{ID: "attempt-work", Task: "work", TaskKey: "work", Current: true,
			Decision: "pass", PassStands: true, Delivered: true, Report: &report.Receipt{ID: "work-result", Status: report.Applied}}},
		PullRequests: []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 41, State: "merged", Merge: merge, Protected: true}},
		Checks: []dispatch.WorkflowCheckSet{{Repository: "acme/widgets", Head: merge, Current: true,
			Checks: []dispatch.WorkflowCheck{{ID: check, State: "unknown"}}}},
	}
	pass, err := json.Marshal(map[string]any{"items": []map[string]any{{"id": passEvent, "seq": passSeq, "type": "result.recorded", "issue_key": child,
		"created_at": "2026-12-31T10:00:00Z", "actor": map[string]string{"kind": "session", "id": "tester-session"},
		"payload": map[string]string{"result_id": "6b0d3f8e-2c1a-4e5b-9f7d-8a6c4e2b0d19", "check_block_id": check, "verdict": "pass",
			"commit_sha": merge, "check_issue": child, "issue": child}}}})
	if err != nil {
		t.Fatal(err)
	}
	var requests []dispatch.CloseRequest
	var closed []bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && req.URL.Path == path+"/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case req.Method == http.MethodGet && req.URL.Path == path+"/events" && req.URL.Query().Get("ids") == "9008":
			_, _ = w.Write(pass)
		case req.Method == http.MethodPost && req.URL.Path == path+"/close":
			var request dispatch.CloseRequest
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
				t.Errorf("read the close request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			requests = append(requests, request)
			passed := snapshot.Checks[0].Checks[0].State == "yes"
			closed = append(closed, passed && snapshot.Open && request.ExpectedRevision == snapshot.Revision)
			switch {
			case !passed:
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": "CLOSE_CHECK_PENDING", "error": check + " has no standing pass"})
			case closed[len(closed)-1]:
				snapshot.Status, snapshot.Open, snapshot.Revision = record.DoneStatus, false, snapshot.Revision+1
				_ = json.NewEncoder(w).Encode(dispatch.CloseRecord{Issue: child, RequestID: request.RequestID,
					ExpectedRevision: request.ExpectedRevision, Outcome: "closed", Revision: snapshot.Revision})
			default:
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": dispatch.CloseRevisionStale, "error": "the issue moved"})
			}
		default:
			t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	st := openOutboxStore(t, isolatedOutboxPool(t))
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
		dispatchProject: project, log: quietLogger(), requestClose: client.RequestClose}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot) error {
		return work.applyTaskSnapshot(ctx, current, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	read := func(stage string, hint intake.IssueHint) ([]dispatch.CloseRequest, []bool) {
		t.Helper()
		if err := queue.reconcile(t.Context(), hint); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests), slices.Clone(closed)
	}
	pending := intake.IssueHint{Issue: child, Revision: 7, Reload: true}
	read("the first read while the check is pending", pending)
	asked, done := read("the read again while the check is pending", pending)
	ids := map[string]bool{}
	for i, request := range asked {
		ids[request.RequestID] = true
		if request.ExpectedRevision != 7 || done[i] {
			t.Fatalf("while %s is pending, close requests %+v closed %v; want any request at revision 7 and none to close", check, asked, done)
		}
	}
	if len(ids) > 1 {
		t.Fatalf("two reads of revision 7 asked %d different closes %+v; want at most one", len(ids), asked)
	}

	mu.Lock()
	snapshot.Revision = passSeq
	snapshot.Checks[0].Checks[0].State = "yes"
	mu.Unlock()
	recorded := intake.IssueHint{Issue: child, Revision: passSeq, Event: passEvent, Kind: "result.recorded"}
	before := len(asked)
	asked, done = read("the required pass", recorded)
	if after := asked[before:]; len(after) != 1 || after[0].ExpectedRevision != passSeq || ids[after[0].RequestID] || !done[before] {
		t.Fatalf("after the required pass of %s at revision %d, close requests %+v closed %v; want one new request at revision %d that closes %s",
			check, passSeq, after, done[before:], passSeq, child)
	}

	before = len(asked)
	if asked, _ = read("the replayed pass", recorded); len(asked) != before {
		t.Fatalf("the replay of the pass after %s closed asked %+v; want no further close request", child, asked[before:])
	}
}
