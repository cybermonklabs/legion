package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestNativeReconcileStartsUnrelatedWorkWhileProductionIsPending(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const production, unrelated = "generated/production/1/default/source", "unrelated"
	const unrelatedAttempt = "4cbdb693-b574-4da0-8c69-5c00ffeb1343"
	const agent, path = "independent-worker", "/api/v2/issues/" + custodyTestIssue
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	productionTake, err := st.ReserveTaskTake(ctx, custodyTestIssue, production, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, productionTake, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	team := productionTake.TeamRun
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /api/v2/openapi":
			writeOutsideTaskTestJSON(t, w, json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
		case "POST " + path + "/tasks/" + unrelated + "/take":
			var take dispatch.TaskTake
			if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.TeamRun != team ||
				take.RequestID == "" || take.ReadinessRevision != 7 {
				t.Errorf("unrelated work was taken under the wrong authority: %+v, %v", take, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: unrelated, TeamRun: team, Attempt: unrelatedAttempt})
		case "PUT " + path + "/runs/" + unrelatedAttempt + "/launches/1":
			var binding report.Binding
			if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || binding.TeamRun != team ||
				binding.BindingID == "" || binding.ReadinessRevision != 8 || binding.Session != "" {
				t.Errorf("unrelated work was launched under the wrong authority: %+v, %v", binding, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			writeOutsideTaskTestJSON(t, w, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
				Workspace: "issue", PlaceKey: custodyTestIssue,
			}})
		default:
			t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	work := dispatch.WorkflowTask{ID: unrelated, Role: "reviewer", Agent: agent, Needs: []string{"input"}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 6,
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: "selected-plan", ProductionCheckRole: "tester", Tasks: []dispatch.WorkflowTask{
			{ID: "source", Role: "implementer", Merges: new(true)}, {ID: "input", Role: "reviewer"}, work,
		}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "source", Key: "source", Role: "implementer", Attempt: "source-attempt", DeliveryReady: new(true)},
			{ID: "input", Key: "input", Role: "reviewer", Attempt: "input-attempt"},
			{ID: production, Key: production, Role: "tester", Attempt: custodyTestAttempt, TeamRun: team, Serves: new("source")},
			{ID: unrelated, Key: unrelated, Role: "reviewer", ReadinessRevision: 6},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "source-attempt", TaskKey: "source", Current: true, PassStands: true, Delivered: true},
			{ID: "input-attempt", TaskKey: "input", Current: true},
			{ID: custodyTestAttempt, TaskKey: production, TeamRun: team, Current: true, Inputs: []dispatch.WorkflowInput{{Attempt: "source-attempt"}},
				Definition: dispatch.WorkflowTask{ID: production, Role: "tester", Type: "production"},
				Launches:   []dispatch.WorkflowLaunch{{Number: 1, Session: "pending-production-tester"}}},
		},
	}
	apply := func() {
		t.Helper()
		if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	if got := r.rt.CallsOf("Spawn"); len(got) != 0 {
		t.Fatalf("work started before its last input was ready: %+v", got)
	}
	snapshot.Revision = 7
	snapshot.Attempts[1].PassStands = true
	snapshot.Attempts[1].Report = &report.Receipt{ID: "independent-input-result", Status: report.Accepted}
	snapshot.Tasks[3].Ready, snapshot.Tasks[3].ReadinessRevision = true, 7
	apply()
	var taken string
	err = st.Pool().QueryRow(ctx, `select attempt::text from task_take_requests
		where issue = $1 and task_key = $2 and team_run::text = $3 and readiness_revision = 7`,
		custodyTestIssue, unrelated, team).Scan(&taken)
	if err != nil || taken != unrelatedAttempt {
		t.Fatalf("the scheduler did not store the unrelated grant while production was pending: %q, %v", taken, err)
	}
	snapshot.Revision = 8
	snapshot.Tasks[3] = dispatch.WorkflowTaskSlot{ID: unrelated, Key: unrelated, Role: "reviewer", TeamRun: team,
		Attempt: unrelatedAttempt, ReadinessRevision: 8, LaunchReady: true}
	snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: unrelatedAttempt, TaskKey: unrelated,
		TeamRun: team, Current: true, Definition: work, Inputs: []dispatch.WorkflowInput{{Attempt: "input-attempt"}}})
	apply()
	expected, err := claim.AgentToken(r.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, unrelated, unrelatedAttempt)
	spawns := r.rt.CallsOf("Spawn")
	if err != nil || !found || launch.ProcessLocator == nil || launch.Claim != expected ||
		len(spawns) != 1 || spawns[0].Spec.Claim != expected || spawns[0].Spec.Role != claim.RoleReviewer {
		t.Fatalf("expected the unrelated worker to start while production was pending: launch %+v, %t, %v; spawns %+v", launch, found, err, spawns)
	}
}
