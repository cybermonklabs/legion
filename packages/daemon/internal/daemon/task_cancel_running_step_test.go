package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
	r.sup.deps.AgentRun = func(claim.Token, uint64) bool { return true }
	_, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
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
			Issue: custodyTestIssue, Tree: custodyTestIssue, Role: role, State: supervise.StateQueued})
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
		if got := m.Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != launch.BindingID || !got.SessionRun.OwesTurn() {
			t.Fatalf("before the cancellation the %s worker has state %s, delivery %+v and owes a turn: %t, want its bound turn, which it owes",
				task, got.State, got.Pending, got.SessionRun.OwesTurn())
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
	var executions []report.LaunchExecution
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch req.Method + " " + req.URL.Path {
		case "GET " + path + "/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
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
	if got := cancelledRun.machine.Claim(); got.State != supervise.StateQueued || got.Pending != nil || got.ProcessEndedAt().IsZero() {
		t.Fatalf("the cancelled task's worker has state %s, holds a delivery %t and ended its process at %v, want its turn and process ended",
			got.State, got.Pending != nil, got.ProcessEndedAt())
	}
	if stored, found, err := st.ReadClaim(ctx, cancelledRun.launch.Claim); err != nil || !found || stored.SessionRun.OwesTurn() ||
		stored.SessionRun.StoppedGeneration != stored.Generation {
		t.Fatalf("the stored claim of the cancelled task's worker is found %t, %v, and owes its turn: %t, with the work stopped up to process %d; want it to owe none, up to process %d",
			found, err, stored.SessionRun.OwesTurn(), stored.SessionRun.StoppedGeneration, stored.Generation)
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
		!got.ProcessEndedAt().IsZero() || !got.SessionRun.OwesTurn() {
		t.Fatalf("the other task's worker has state %s, holds its delivery %t, ended its process at %v and owes its turn: %t, want its turn still running",
			got.State, got.Pending != nil && got.Pending.ID == keptRun.launch.BindingID, got.ProcessEndedAt(), got.SessionRun.OwesTurn())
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

	stopped := cancelledRun.machine.Claim().Generation
	if err := cancelledRun.machine.StartTaskProcess(ctx, "", false, supervise.EndsWithIssue, nil); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the next start of that worker", cancelledRun.machine.Wait)
	starts := append(r.rt.CallsOf("Spawn"), r.rt.CallsOf("Resume")...)
	if next := starts[len(starts)-1].Spec; len(starts) != 3 || next.Claim != cancelledRun.launch.Claim || next.Generation <= stopped ||
		next.CutTurn || next.StoppedGeneration != stopped {
		t.Errorf("start %d, of %s as process %d, says that a turn was cut off: %t, and that the work up to process %d was stopped; want the third, of %s, with no such turn and %d",
			len(starts), next.Claim, next.Generation, next.CutTurn, next.StoppedGeneration, cancelledRun.launch.Claim, stopped)
	}
}

func TestTheTurnThatEndedWithItsPodIsOwedUntilItsTaskLeavesTheAgent(t *testing.T) {
	t.Parallel()
	const cut, other = "review", "test"
	const cutAttempt, otherAttempt = "0f4c3f0e-8f43-4a8e-9a55-0d6f3b1c2a71", "5b7e2d14-3c6a-4f0b-8e1d-9a2c4b6d8e03"
	const newAttempt = "c2b1a7de-64f0-4b0e-9f0c-2f6f3f0f9a15"
	const agent, otherAgent = claim.Agent("task-reviewer"), claim.Agent("second-reviewer")
	for name, tc := range map[string]struct {
		architect   bool
		waits       bool
		outside     bool
		startFails  bool
		corrected   bool
		nextRan     bool
		neverRan    bool
		noTurn      bool
		running     bool
		secondExits bool
		noNext      bool
		second      bool
		secondEnded bool
		earlier     bool
		replaced    bool
		next        claim.Agent
		reported    bool
		movesTo     claim.Agent
		owes        bool
	}{
		"the plan cancels the task while its next launch waits for a pod":                 {},
		"the plan cancels the task before its next launch is saved":                       {noNext: true},
		"the plan cancels the task after a turn that ended before its pod":                {noNext: true, noTurn: true},
		"the plan cancels the task in the turn of an agent that has another one":          {running: true, noNext: true, second: true, owes: true},
		"the plan cancels the task of an agent whose pod ended in the turn of another":    {noNext: true, second: true, secondExits: true, owes: true},
		"the task goes to another agent after the pod ended in the turn of another task":  {noNext: true, second: true, secondExits: true, movesTo: otherAgent, owes: true},
		"the plan cancels the task of an agent that has another one":                      {second: true, owes: true},
		"the plan cancels the task of an agent that finished another one in that process": {second: true, secondEnded: true},
		"the plan cancels a task that waits for an agent whose own turn was cut":          {neverRan: true, owes: true},
		"the plan cancels a task that asked nothing after the cut turn of another one":    {earlier: true, running: true, noTurn: true, noNext: true, owes: true},
		"the task gets a new attempt, and this one has no report":                         {noNext: true, replaced: true},
		"the task gets a new attempt after the report of this one":                        {noNext: true, replaced: true, reported: true, owes: true},
		"another agent gets the new attempt after the report of this one":                 {noNext: true, replaced: true, reported: true, next: otherAgent},
		"another agent gets the new attempt, and the agent before has another task":       {second: true, noNext: true, replaced: true, reported: true, next: otherAgent, owes: true},
		"the task goes to another agent":                                                  {movesTo: otherAgent},
		"the task goes to another agent, and the agent before has another one":            {second: true, movesTo: otherAgent, owes: true},
		"the same agent goes on with the task":                                            {movesTo: agent, owes: true},
		"the plan cancels the task after the next start failed":                           {noNext: true, noTurn: true, startFails: true},
		"the plan cancels the task of an agent whose other task has not started":          {noNext: true, waits: true},
		"the plan cancels a task after the cut turn of one of another issue":              {earlier: true, outside: true, running: true, noTurn: true, noNext: true, owes: true},
		"the task of an agent that has another one gets a corrected repository":           {noNext: true, second: true, replaced: true, corrected: true, owes: true},
		"the pod ended in the turn of the new attempt, which the same process served":     {noNext: true, replaced: true, nextRan: true, owes: true},
		"another agent gets the new attempt after the report of an architect":             {architect: true, noNext: true, replaced: true, reported: true, next: otherAgent, owes: true},
		"the plan cancels the task of an architect in its turn":                           {architect: true, running: true, noNext: true, owes: true},
		"the plan cancels the task of an architect whose pod ended in its turn":           {architect: true, noNext: true, owes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.AgentRun = func(claim.Token, uint64) bool { return true }
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			name, role := agent, claim.RoleReviewer
			if tc.architect {
				name, role = claim.Agent(claim.RoleArchitect), claim.RoleArchitect
			}
			token, err := claim.AgentToken(r.project, custodyTestIssue, name)
			if err != nil {
				t.Fatal(err)
			}
			m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: token, Project: r.project,
				Issue: custodyTestIssue, Tree: custodyTestIssue, Role: role, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			r.conns.Register(token, fake.NewConn())
			if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
				t.Fatal(err)
			}
			r.sayReady(token, m)
			c := m.Claim()

			var team string
			take := func(task, attempt string) {
				t.Helper()
				saved, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskTake(ctx, saved, attempt); err != nil {
					t.Fatal(err)
				}
				team = saved.TeamRun
			}
			reserve := func(task, attempt string, number uint64) store.SavedTaskLaunch {
				t.Helper()
				launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: attempt, Launch: number}, team, token)
				if err != nil {
					t.Fatal(err)
				}
				return launch
			}
			bind := func(launch store.SavedTaskLaunch) {
				t.Helper()
				if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskSession(ctx, launch, c.Session); err != nil {
					t.Fatal(err)
				}
			}
			asks := func() {
				t.Helper()
				if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
					t.Fatal(err)
				}
				testwait.Returns(t, "the turn to be recorded", m.Wait)
			}
			loses := func(owes bool) {
				t.Helper()
				if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
					t.Fatal(err)
				}
				testwait.Returns(t, "the end of the process to be recorded", m.Wait)
				if got := m.Claim(); got.State != supervise.StateQueued || got.SessionRun.OwesTurn() != owes || got.Generation != c.Generation {
					t.Fatalf("after the end of the pod the agent is %s at generation %d and owes a turn: %t, want it queued at %d and owing one: %t",
						got.State, got.Generation, got.SessionRun.OwesTurn(), c.Generation, owes)
				}
			}
			if tc.earlier {
				take(other, otherAttempt)
				source := custodyTestIssue
				if tc.outside {
					source = "SOURCE-11"
				}
				before, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: source, Task: other, Attempt: otherAttempt, Launch: 1}, team, token)
				if err != nil {
					t.Fatal(err)
				}
				bind(before)
				asks()
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				loses(true)
				if err := st.RecordTaskProcessExit(ctx, before); err != nil {
					t.Fatal(err)
				}
				if err := m.StartTaskProcess(ctx, "", false, supervise.EndsWithIssue, nil); err != nil {
					t.Fatal(err)
				}
				r.sayReady(token, m)
				c = m.Claim()
			}
			take(cut, cutAttempt)
			first := reserve(cut, cutAttempt, 1)
			if !tc.neverRan {
				bind(first)
			}
			var second store.SavedTaskLaunch
			if tc.second {
				take(other, otherAttempt)
				second = reserve(other, otherAttempt, 1)
				bind(second)
			}
			if tc.waits {
				take(other, otherAttempt)
				reserve(other, otherAttempt, 1)
			}
			if tc.nextRan {
				bind(reserve(cut, newAttempt, 1))
			}

			if !tc.noTurn {
				asks()
			}
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if !tc.running {
				loses(!tc.noTurn)
			}
			if tc.secondExits {
				if err := st.RecordTaskProcessExit(ctx, second); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.neverRan && !tc.running && !tc.corrected {
				if err := st.RecordTaskProcessExit(ctx, first); err != nil {
					t.Fatal(err)
				}
				if !tc.noNext {
					reserve(cut, cutAttempt, 2)
				}
			}

			if tc.startFails {
				failed := fake.SpawnResult{Err: runtime.ErrTaskPodHeld}
				r.rt.ScriptSpawn(failed)
				r.rt.ScriptResume(failed)
				if err := m.StartTaskProcess(ctx, "", false, supervise.EndsWithIssue, nil); !errors.Is(err, runtime.ErrTaskPodHeld) || m.Claim().Generation != c.Generation+1 || !m.Claim().RunsNothing() {
					t.Fatalf("UNKNOWN: the next start gave %v and left the agent %s at process %d, want it to fail as process %d", err, m.Claim().State, m.Claim().Generation, c.Generation+1)
				}
			}

			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Revision: 6, Status: "in_progress", Open: true, Labeled: true,
				Tasks: []dispatch.WorkflowTaskSlot{{ID: cut, Key: cut, Role: "reviewer", Attempt: cutAttempt, TeamRun: team, Cancelled: tc.movesTo == "" && !tc.replaced}},
				Attempts: []dispatch.WorkflowAttempt{{ID: cutAttempt, Task: cut, TaskKey: cut, Current: true, TeamRun: team,
					Definition: dispatch.WorkflowTask{ID: cut, Role: "reviewer"}}}}
			if tc.reported {
				snapshot.Attempts[0].Report = &report.Receipt{ID: "cut-result", Issue: custodyTestIssue, Run: cutAttempt, Launch: 1, Session: c.Session, Status: report.Accepted}
			}
			if tc.corrected {
				snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: c.Session, Agent: string(name), EndResult: report.RepositoryCorrected}}
			}
			if tc.replaced {
				next := snapshot.Attempts[0]
				next.Launches = nil
				next.ID, next.Report, next.Previous, next.Definition.Agent = newAttempt, nil, cutAttempt, string(tc.next)
				snapshot.Tasks[0].Attempt, snapshot.Attempts[0].Current = newAttempt, false
				snapshot.Attempts = append(snapshot.Attempts, next)
			}
			if tc.second || tc.earlier && !tc.outside || tc.waits {
				attempt := dispatch.WorkflowAttempt{ID: otherAttempt, Task: other, TaskKey: other, Current: true, TeamRun: team,
					Definition: dispatch.WorkflowTask{ID: other, Role: "reviewer"}}
				if tc.secondEnded {
					attempt.Report = &report.Receipt{ID: "other-result", Issue: custodyTestIssue, Run: otherAttempt, Launch: 1, Session: c.Session, Status: report.Accepted}
				}
				snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: other, Key: other, Role: "reviewer", Attempt: otherAttempt, TeamRun: team})
				snapshot.Attempts = append(snapshot.Attempts, attempt)
			}
			work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: r.project,
				outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
			if tc.movesTo == "" {
				err = work.settleTaskDeliveries(ctx, snapshot)
			} else {
				var worker claim.Token
				if worker, err = claim.AgentToken(r.project, custodyTestIssue, tc.movesTo); err != nil {
					t.Fatal(err)
				}
				_, err = work.endFormerTaskAgents(ctx, snapshot, cut, worker)
			}
			if err != nil {
				t.Fatalf("read the task's snapshot: %v", err)
			}
			stored, found, err := st.ReadClaim(ctx, token)
			if err != nil || !found {
				t.Fatalf("read the agent's claim: found %t, %v", found, err)
			}
			if got := m.Claim(); got.SessionRun.OwesTurn() != tc.owes || stored.SessionRun.OwesTurn() != tc.owes {
				t.Errorf("the agent owes the turn: %t, in the store: %t; want %t", got.SessionRun.OwesTurn(), stored.SessionRun.OwesTurn(), tc.owes)
			}
			if stopped := stored.SessionRun.StoppedGeneration; (stopped == c.Generation) == tc.owes || stopped != 0 && stopped != c.Generation {
				t.Errorf("the work of the agent counts as stopped up to process %d; its last process is %d, and the work of it was stopped: %t", stopped, c.Generation, !tc.owes)
			}
		})
	}
}
