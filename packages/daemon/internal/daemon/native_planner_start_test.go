package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

// A root's planner is a task of the plan selected for it, and the daemon starts it when Dispatch
// reports the task ready (applyTaskSnapshot, taskgraph.Decide, launchSelectedTask). Dispatch holds
// back only a task that produces work until the design is approved (INFRA-3570 R37; Dispatch
// RequiresSourceApproval), and the daemon reads neither the approval nor the root's children to
// start a task. So the planner starts on the selected plan with or without the approval, and a
// child the root's stop still holds does not hold it. The control stops the root itself.
func TestANativeRootStartsItsPlannerOnItsSelectedPlanWhetherOrNotItsDesignIsApprovedWhileItsChildIsStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		approved    bool
		rootStopped bool
	}{
		{name: "the design approved", approved: true},
		{name: "the design not approved", approved: false},
		{name: "control: the root itself stopped", approved: true, rootStopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const planner, child = "plan", "LEGION-210"
			const plannerAttempt = "6f0c2a52-6a3f-4c36-9d55-0f6b4bb2f1d1"
			const path = "/api/v2/issues/" + custodyTestIssue
			st := taskCustodyTestStore(t)
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			stop := func(key, by string, seq int64) {
				t.Helper()
				records := record.NewStore()
				if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					if _, err := records.MarkStopped(ctx, tx, []string{key}, by); err != nil {
						return err
					}
					_, err := records.HoldStopSeq(ctx, tx, key, by, seq)
					return err
				}); err != nil {
					t.Fatalf("stop %s by %s at its own %d: %v", key, by, seq, err)
				}
			}
			recordtest.Seed(t, st.Pool(), record.Issue{Key: child, Project: "LEGION", Tree: custodyTestIssue, Parent: record.ParentOf(custodyTestIssue),
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "the stopped child", Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 2}, phase.Done)
			stop(child, custodyTestIssue, 2)
			if tc.rootStopped {
				stop(custodyTestIssue, "OTHER-1", 1)
			}
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			var team atomic.Value
			var takes, launches atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case "GET /api/v2/openapi":
					writeOutsideTaskTestJSON(t, w, json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
				case "POST " + path + "/tasks/" + planner + "/take":
					takes.Add(1)
					var take dispatch.TaskTake
					if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.TeamRun == "" || take.RequestID == "" || take.ReadinessRevision != 6 {
						t.Errorf("the planner was taken under the wrong authority: %+v, %v", take, err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					team.Store(take.TeamRun)
					writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: planner, TeamRun: take.TeamRun, Attempt: plannerAttempt})
				case "PUT " + path + "/runs/" + plannerAttempt + "/launches/1":
					launches.Add(1)
					var binding report.Binding
					if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || binding.TeamRun != team.Load() ||
						binding.BindingID == "" || binding.ReadinessRevision != 7 || binding.Session != "" {
						t.Errorf("the planner was launched under the wrong authority: %+v, %v", binding, err)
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
			plan := dispatch.WorkflowTask{ID: planner, Role: "planner", Agent: "planner"}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 6,
				Approval: dispatch.WorkflowApprovalBasis{Required: true, Approved: tc.approved, Revision: 6,
					Cited: []dispatch.WorkflowApprovalInput{{ArtifactID: "spec", Name: "spec", Version: 1, Approved: tc.approved}}},
				Children:  []dispatch.WorkflowChild{{WorkflowIssueState: dispatch.WorkflowIssueState{Issue: child, Status: "in_progress", Open: true}, Labeled: true}},
				Admission: dispatch.WorkflowAdmission{Eligible: true},
				Plan: &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{
					plan, {ID: "build", Role: "implementer", Needs: []string{planner}},
				}},
				Tasks: []dispatch.WorkflowTaskSlot{
					{ID: planner, Key: planner, Role: "planner", Ready: true, ReadinessRevision: 6},
					{ID: "build", Key: "build", Role: "implementer", ReadinessRevision: 6},
				},
			}
			apply := func() {
				t.Helper()
				if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
					t.Fatal(err)
				}
			}
			apply()
			var taken string
			err := st.Pool().QueryRow(ctx, `select coalesce(attempt::text, '') from task_take_requests
				where issue = $1 and task_key = $2 and readiness_revision = 6`, custodyTestIssue, planner).Scan(&taken)
			if tc.rootStopped {
				if !errors.Is(err, pgx.ErrNoRows) || takes.Load() != 0 || len(r.rt.CallsOf("Spawn")) != 0 {
					t.Fatalf("the stopped root's planner should have no grant, take or spawn: grant %q, lookup error %v, %d take requests, spawns %+v",
						taken, err, takes.Load(), r.rt.CallsOf("Spawn"))
				}
				return
			}
			if err != nil || taken != plannerAttempt || takes.Load() != 1 {
				t.Fatalf("the daemon did not take the root's ready planner on its selected plan: grant %q, %v, %d take requests", taken, err, takes.Load())
			}
			held, _ := team.Load().(string)
			snapshot.Revision = 7
			snapshot.Tasks[0] = dispatch.WorkflowTaskSlot{ID: planner, Key: planner, Role: "planner", TeamRun: held, Attempt: plannerAttempt,
				ReadinessRevision: 7, LaunchReady: true}
			snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: plannerAttempt, TaskKey: planner, TeamRun: held, Current: true, Definition: plan}}
			apply()
			launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, planner, plannerAttempt)
			spawns := r.rt.CallsOf("Spawn")
			if err != nil || !found || launch.ProcessLocator == nil || launches.Load() == 0 ||
				len(spawns) != 1 || spawns[0].Spec.Role != claim.RolePlanner || spawns[0].Spec.Claim != launch.Claim {
				t.Fatalf("the daemon did not start the root's planner: launch %+v, %t, %v, %d launch confirmations; spawns %+v",
					launch, found, err, launches.Load(), spawns)
			}
		})
	}
}
