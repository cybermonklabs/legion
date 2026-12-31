package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestAPlanThatCancelsARunningTaskEndsItsTurnAndLeavesTheOtherTaskWorking(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const dropped, kept = "review", "test"
	const droppedAttempt, keptAttempt = "0f4c3f0e-8f43-4a8e-9a55-0d6f3b1c2a71", "5b7e2d14-3c6a-4f0b-8e1d-9a2c4b6d8e03"
	const path = "/api/v2/issues/" + custodyTestIssue
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	type running struct {
		machine *supervise.Machine
		launch  store.SavedTaskLaunch
		shown   dispatch.WorkflowLaunch
	}
	start := func(task, attempt string, agent claim.Agent, role claim.Role) running {
		t.Helper()
		take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
			t.Fatal(err)
		}
		token, err := claim.AgentToken(r.project, custodyTestIssue, agent)
		if err != nil {
			t.Fatal(err)
		}
		m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: r.project,
			Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: role, State: supervise.StateQueued})
		if err != nil {
			t.Fatal(err)
		}
		r.conns.Register(token, fake.NewConn())
		if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatal(err)
		}
		r.sayReady(token, m)
		key := claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: attempt, Launch: 1}
		launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, token)
		if err != nil {
			t.Fatal(err)
		}
		c := m.Claim()
		if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskSession(ctx, launch, c.Session); err != nil {
			t.Fatal(err)
		}
		if err := m.Handle(ctx, supervise.RequestDeliver{Claim: token, ID: launch.BindingID, Task: "Do the " + task + ".",
			PlanTask: task, TaskLaunch: &key, TaskLaunchProof: launch.TaskLaunchProof}); err != nil {
			t.Fatal(err)
		}
		if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: launch.BindingID}); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the turn of "+task+" to be recorded", m.Wait)
		if got := m.Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != launch.BindingID {
			t.Fatalf("before the cancellation the %s worker has state %s and delivery %+v, want its bound turn", task, got.State, got.Pending)
		}
		return running{machine: m, launch: launch, shown: dispatch.WorkflowLaunch{Number: 1, Session: c.Session, Agent: string(agent)}}
	}
	cancelledRun := start(dropped, droppedAttempt, "task-reviewer", claim.RoleReviewer)
	keptRun := start(kept, keptAttempt, "task-tester", claim.RoleTester)
	team := cancelledRun.launch.TeamRun

	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Revision: 6, Status: "in_progress", Open: true, Labeled: true,
		Plan: &dispatch.WorkflowPlan{ID: "owner-plan", Source: "owner", ArtifactID: new("plan-document"), Version: new(2),
			Tasks: []dispatch.WorkflowTask{{ID: kept, Role: "tester"}}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: dropped, Key: dropped, Role: "reviewer", Attempt: droppedAttempt, TeamRun: team,
				Cancelled: true, CancelReason: new("the owner no longer wants this review")},
			{ID: kept, Key: kept, Role: "tester", Attempt: keptAttempt, TeamRun: team},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: droppedAttempt, Task: dropped, TaskKey: dropped, Current: true, TeamRun: team,
				Definition: dispatch.WorkflowTask{ID: dropped, Role: "reviewer"}, Launches: []dispatch.WorkflowLaunch{cancelledRun.shown}},
			{ID: keptAttempt, Task: kept, TaskKey: kept, Current: true, TeamRun: team,
				Definition: dispatch.WorkflowTask{ID: kept, Role: "tester"}, Launches: []dispatch.WorkflowLaunch{keptRun.shown}},
		},
	}
	var mu sync.Mutex
	var closes []dispatch.TaskReleaseClose
	var executions []report.LaunchExecution
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch req.Method + " " + req.URL.Path {
		case "GET " + path + "/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case "POST " + path + "/tasks/" + dropped + "/release/close":
			var released dispatch.TaskReleaseClose
			if err := json.NewDecoder(req.Body).Decode(&released); err != nil {
				t.Errorf("read the release close: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			closes = append(closes, released)
			_ = json.NewEncoder(w).Encode(dispatch.TaskRelease{Task: dropped, ReleaseID: "1d2a7c3e-6b5f-4e8d-9c0a-3f1e2d4c5b6a",
				ClosedAt: new(time.Now().UTC())})
		case "PUT " + path + "/runs/" + droppedAttempt + "/launches/1/execution":
			var execution report.LaunchExecution
			if err := json.NewDecoder(req.Body).Decode(&execution); err != nil {
				t.Errorf("read the launch execution: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			executions = append(executions, execution)
			_ = json.NewEncoder(w).Encode(report.LaunchExecutionReceipt{})
		default:
			t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot) error {
		return work.applyTaskSnapshot(ctx, current, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: custodyTestIssue, Revision: snapshot.Revision, Reload: true}); err != nil {
		t.Fatalf("apply the plan that cancels the running %s task: %v", dropped, err)
	}
	mu.Lock()
	gotCloses := append([]dispatch.TaskReleaseClose(nil), closes...)
	mu.Unlock()
	if len(gotCloses) != 1 || gotCloses[0].TeamRun != team || gotCloses[0].Attempt != droppedAttempt {
		t.Fatalf("release closes = %+v, want one for the cancelled attempt %s under team %s", gotCloses, droppedAttempt, team)
	}
	if got := cancelledRun.machine.Claim(); got.State != supervise.StateQueued || got.Pending != nil || got.ProcessEndedAt().IsZero() {
		t.Fatalf("the cancelled task's worker has state %s, holds a delivery %t and ended its process at %v, want its turn and process ended",
			got.State, got.Pending != nil, got.ProcessEndedAt())
	}
	stops := r.rt.CallsOf("Stop")
	if len(stops) != 1 || stops[0].Locator.Claim != cancelledRun.launch.Claim {
		t.Fatalf("runtime stops = %+v, want one, of the cancelled task's process", stops)
	}
	ended, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, dropped, droppedAttempt)
	if err != nil || !found || ended.Launch != 1 || ended.BindingID != cancelledRun.launch.BindingID || ended.EndedAt == nil {
		t.Fatalf("the cancelled task's launch = %+v, found %t, %v; want its one launch recorded ended", ended, found, err)
	}

	var kinds []string
	if err := st.Pool().QueryRow(ctx, `select coalesce(array_agg(distinct kind), '{}') from outbox where issue = $1`, custodyTestIssue).
		Scan(&kinds); err != nil {
		t.Fatal(err)
	}
	queued := make([]record.OutboxKind, 0, len(kinds))
	for _, kind := range kinds {
		queued = append(queued, record.OutboxKind(kind))
	}
	runner := &outbox{project: r.project, dispatchProject: "LEGION", pool: st.Pool(), records: record.NewStore(), trees: st,
		supervisor: r.sup, dispatch: client, log: quietLogger(), now: time.Now}
	if drained, _ := runner.drain(ctx, custodyTestIssue, queued); !drained {
		t.Fatalf("the outbox could not run the rows %v that the cancellation queued", queued)
	}
	var left int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1`, custodyTestIssue).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d outbox rows of kinds %v are left after the drain, %v; want none", left, queued, err)
	}
	mu.Lock()
	gotExecutions := append([]report.LaunchExecution(nil), executions...)
	mu.Unlock()
	if len(gotExecutions) != 1 || gotExecutions[0].BindingID != cancelledRun.launch.BindingID || gotExecutions[0].TeamRun != team ||
		gotExecutions[0].EndedAt == nil {
		t.Fatalf("launch executions sent to Dispatch = %+v, want one that ends the cancelled task's launch", gotExecutions)
	}

	if got := keptRun.machine.Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != keptRun.launch.BindingID ||
		!got.ProcessEndedAt().IsZero() {
		t.Fatalf("the other task's worker has state %s, holds its delivery %t and ended its process at %v, want its turn still running",
			got.State, got.Pending != nil && got.Pending.ID == keptRun.launch.BindingID, got.ProcessEndedAt())
	}
	if held, err := st.TaskProcessHeld(ctx, keptRun.machine.Claim()); err != nil || !held {
		t.Fatalf("the other task's launch holds its process = %t, %v; want it held", held, err)
	}
	var takes, launches int
	if err := st.Pool().QueryRow(ctx, `select (select count(*) from task_take_requests where issue = $1 and task_key = $2),
		(select count(*) from task_agent_launches where issue = $1 and task_key = $2)`, custodyTestIssue, dropped).Scan(&takes, &launches); err != nil {
		t.Fatal(err)
	}
	if takes != 1 || launches != 1 {
		t.Fatalf("the cancelled task has %d take requests and %d launches, want only its first of each", takes, launches)
	}
	if spawns := r.rt.CallsOf("Spawn"); len(spawns) != 2 {
		t.Fatalf("runtime spawns = %d, want only the two first launches", len(spawns))
	}
}
