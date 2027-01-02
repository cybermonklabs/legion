package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const taskExecutionKind = record.OutboxKind("task_launch_execution")

func TestOutsideTaskLaunchExecutionUsesExactObservedEvidenceAndRetries(t *testing.T) {
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = configuredExecutionSpecs{}
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	clock := &heldClock{}
	r.sup.deps.Clock = clock
	r.rt.Now = func() time.Time { return clock.Now().Add(-time.Millisecond) }
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.ReserveTaskTake(ctx, custodyTestIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	const source, task = "SOURCE-11", "build"
	basis, err := json.Marshal(dispatch.TaskTake{TeamIssue: custodyTestIssue,
		Capability: &dispatch.TaskCapability{Repository: "owner/repository", Role: "implementer"}})
	if err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveOutsideTaskTake(ctx, custodyTestIssue, team.TeamRun, source, task, 7, string(basis))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	first := claim.TaskLaunch{Issue: source, Task: task, Attempt: custodyTestAttempt, Launch: 1}
	models := []string{"observed/first", "observed/second"}
	wants := make(map[executionRequest]int)
	keys := []claim.TaskLaunch{first, {Issue: source, Task: task, Attempt: custodyTestAttempt, Launch: 2}}
	for n, key := range keys {
		worker, machine, conn := readyExecutionWorker(t, r, life.Epoch, fmt.Sprintf("observer-%d", n+1))
		c := machine.Claim()
		launch, err := st.ReserveTaskLaunch(ctx, key, team.TeamRun, worker)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskSession(ctx, launch, c.Session); err != nil {
			t.Fatal(err)
		}
		if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
			t.Fatal(err)
		}
		if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: worker, ID: launch.BindingID, Task: "Run the bound task.",
			TaskLaunch: &key, TaskLaunchProof: launch.TaskLaunchProof}); err != nil {
			t.Fatal(err)
		}
		assertExecutionCount(t, st, n*2)
		executionAnswer(t, machine, worker, c.Generation, conn.Sequence(), "must-not-record-before-turn")
		assertExecutionCount(t, st, n*2)
		if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: launch.BindingID}); err != nil {
			t.Fatal(err)
		}
		executionAnswer(t, machine, worker, c.Generation+1, conn.Sequence(), "wrong-generation")
		executionAnswer(t, machine, worker, c.Generation, conn.Sequence()+1, "wrong-connection")
		assertExecutionCount(t, st, n*2)
		executionAnswer(t, machine, worker, c.Generation, conn.Sequence(), models[n])
		executionAnswer(t, machine, worker, c.Generation, conn.Sequence(), "observed/later-fallback")
		assertExecutionCount(t, st, n*2+1)
		if err := machine.DropTaskDelivery(ctx, key); err != nil {
			t.Fatal(err)
		}
		clock.advance(time.Second)
		ended := r.rt.Now().UTC().Truncate(time.Microsecond)
		if n == 0 {
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := machine.StopTaskProcess(ctx, c.Generation); err != nil {
				t.Fatal(err)
			}
			if machine.Claim().ProcessEndedAt().IsZero() {
				t.Fatal("the exact process has no confirmed end")
			}
		}
		exact, err := st.ReadTaskLaunch(ctx, key, team.TeamRun)
		if err != nil || exact.ProcessLocator == nil || exact.Session != c.Session || exact.ProcessGeneration != c.Generation {
			t.Fatalf("recovery did not find the exact registered launch: found locator %t, generation %d, err %v",
				exact.ProcessLocator != nil, exact.ProcessGeneration, err)
		}
		different := *exact.ProcessLocator
		different.Incarnation += "-stale"
		if err := st.RecordTaskScopeEnd(ctx, exact, runtime.Observation{Kind: runtime.Gone, At: ended, Locator: different}); !errors.Is(err, store.ErrTaskCustodyChanged) {
			t.Fatalf("recovery accepted a different process incarnation: %v", err)
		}
		assertExecutionCount(t, st, n*2+1)
		observation := runtime.Observation{Kind: runtime.Gone, At: ended, Locator: *exact.ProcessLocator}
		if err := st.RecordTaskScopeEnd(ctx, exact, observation); err != nil {
			t.Fatal(err)
		}
		observation.At = ended.Add(time.Second)
		if err := st.RecordTaskScopeEnd(ctx, exact, observation); err != nil {
			t.Fatal(err)
		}
		assertExecutionCount(t, st, n*2+2)
		if _, err := st.ReserveTaskLaunch(ctx, key, team.TeamRun, worker); !errors.Is(err, store.ErrTaskCustodyChanged) {
			t.Fatalf("reserve ended launch %d again: %v", key.Launch, err)
		}
		path := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d/execution", key.Issue, key.Attempt, key.Launch)
		wants[executionRequest{Path: path, Binding: launch.BindingID, Team: team.TeamRun, Model: models[n]}] = 1
		wants[executionRequest{Path: path, Binding: launch.BindingID, Team: team.TeamRun,
			Scope: report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: c.Session, Generation: c.Generation, At: ended}}] = 1
	}

	worker, machine, _ := readyExecutionWorker(t, r, life.Epoch, "uncertain-exit-worker")
	c := machine.Claim()
	uncertainKey := claim.TaskLaunch{Issue: source, Task: "other", Attempt: "f9e44ae1-95f7-4307-ac07-a812051137bd", Launch: 1}
	uncertain, err := st.ReserveTaskLaunch(ctx, uncertainKey, team.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, uncertain, c.Session); err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, uncertain, c.Generation); err != nil {
		t.Fatal(err)
	}
	uncertain, err = st.ReadTaskLaunch(ctx, uncertainKey, team.TeamRun)
	if err != nil || uncertain.ProcessLocator == nil {
		t.Fatalf("read possibly missing process: locator %t, err %v", uncertain.ProcessLocator != nil, err)
	}
	if err := st.RecordObservedTaskExit(ctx, uncertain, runtime.Observation{Kind: runtime.NotRecordedProcess,
		At: clock.Now(), Locator: *uncertain.ProcessLocator}); err != nil {
		t.Fatal(err)
	}
	if !machine.Claim().ProcessEndedAt().IsZero() {
		t.Fatal("disappearance unexpectedly supplied the supervisor's confirmed end")
	}
	assertExecutionCount(t, st, 4)

	var mu sync.Mutex
	var calls []executionRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var proof report.LaunchExecution
		if req.Method != http.MethodPut || json.NewDecoder(req.Body).Decode(&proof) != nil {
			http.Error(w, "invalid launch execution request", http.StatusBadRequest)
			return
		}
		seen := executionRequest{Path: req.URL.Path, Binding: proof.BindingID, Team: proof.TeamRun}
		if proof.ExecutionModel != nil {
			seen.Model = *proof.ExecutionModel
		}
		if proof.ScopeEnd != nil {
			seen.Scope = *proof.ScopeEnd
			seen.Scope.At = seen.Scope.At.UTC()
		}
		mu.Lock()
		calls = append(calls, seen)
		mu.Unlock()
		writeOutsideTaskTestJSON(t, w, report.LaunchExecutionReceipt{ScopeEnd: proof.ScopeEnd})
	}))
	t.Cleanup(server.Close)
	clockNow := time.Now().UTC().Add(time.Hour)
	newOutbox := func(transport http.RoundTripper) *outbox {
		return &outbox{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", project: "legion",
			log: quietLogger(), now: func() time.Time { return clockNow }, dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), transport)}
	}
	firstSender := newOutbox(&lostTakeResponse{RoundTripper: server.Client().Transport})
	drained, _ := firstSender.drain(ctx, custodyTestIssue, []record.OutboxKind{taskExecutionKind})
	if !drained {
		t.Fatal("the executing team's lane could not drain its due observations")
	}
	assertExecutionCount(t, st, 1)
	clockNow = clockNow.Add(time.Hour)
	restarted := newOutbox(server.Client().Transport)
	drained, _ = restarted.drain(ctx, custodyTestIssue, []record.OutboxKind{taskExecutionKind})
	if !drained {
		t.Fatal("the restarted sender could not drain the durable retry")
	}
	assertExecutionCount(t, st, 0)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 5 || !slices.Contains(calls[1:], calls[0]) {
		t.Fatalf("observed PUTs %+v, want four exact observations and an identical lost-reply retry", calls)
	}
	wants[calls[0]]++
	got := make(map[executionRequest]int)
	for _, call := range calls {
		got[call]++
	}
	if !reflect.DeepEqual(got, wants) {
		t.Fatalf("wire source/launch/team/observation = %+v, want %+v", got, wants)
	}
}

func TestARecordedTaskLaunchEndReachesDispatchBeforeTheNextOutboxSweep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, source string
	}{
		{name: "the scope end of an outside task", source: "SOURCE-11"},
		{name: "the process exit of an own task", source: custodyTestIssue},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.Runtime = &scopeEndRuntime{Runtime: r.rt}
			life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			const task = "build"
			take, err := func() (store.SavedTaskTake, error) {
				if row.source == custodyTestIssue {
					return st.ReserveTaskTake(ctx, custodyTestIssue, task, 1)
				}
				if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
					return store.SavedTaskTake{}, err
				}
				team, err := st.ReserveTaskTake(ctx, custodyTestIssue, "@plan", 1)
				if err != nil {
					return store.SavedTaskTake{}, err
				}
				basis, err := json.Marshal(dispatch.TaskTake{TeamIssue: custodyTestIssue,
					Capability: &dispatch.TaskCapability{Repository: "owner/repository", Role: "implementer"}})
				if err != nil {
					return store.SavedTaskTake{}, err
				}
				return st.ReserveOutsideTaskTake(ctx, custodyTestIssue, team.TeamRun, row.source, task, 7, string(basis))
			}()
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			worker, machine, _ := readyExecutionWorker(t, r, life.Epoch, "ending-worker")
			c := machine.Claim()
			key := claim.TaskLaunch{Issue: row.source, Task: task, Attempt: custodyTestAttempt, Launch: 1}
			launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(st.RecordTaskSession(ctx, launch, c.Session), st.BindTaskProcess(ctx, launch, c.Generation)); err != nil {
				t.Fatal(err)
			}
			saved, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
			if err != nil || saved.ProcessLocator == nil || saved.Session != c.Session {
				t.Fatalf("the bound launch is %+v (%v), want the worker's process and session", saved, err)
			}

			sent := make(chan report.LaunchExecution, 4)
			server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				var execution report.LaunchExecution
				want := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d/execution", key.Issue, key.Attempt, key.Launch)
				if req.Method != http.MethodPut || req.URL.Path != want || json.NewDecoder(req.Body).Decode(&execution) != nil {
					t.Errorf("Dispatch received %s %s, want the PUT of %s", req.Method, req.URL.Path, want)
					http.Error(rw, "not the launch's execution", http.StatusBadRequest)
					return
				}
				sent <- execution
				writeOutsideTaskTestJSON(t, rw, report.LaunchExecutionReceipt{ScopeEnd: execution.ScopeEnd})
			}))
			t.Cleanup(server.Close)
			clock := &heldClock{at: time.Now().UTC().Add(time.Hour)}
			runner := &outbox{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", project: "legion", log: quietLogger(),
				dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport), supervisor: r.sup, sweepEvery: time.Hour,
				runs: func(lane record.OutboxLane) bool { return lane == record.LaneRecord }, owedDelivered: tellCoreNothing,
				corePoint: refuseCorePoint, coreNow: time.Now}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, outbox: runner, dispatchProject: "LEGION", log: quietLogger()}
			w.outboxWake.Store(runner)
			st.PublishTaskLaunchExecutions(w.wakeTaskLaunchExecution)
			runLanes(t, runner, clock)

			if err := w.recordObservedTaskLaunchExit(ctx, saved, runtime.Observation{Locator: *saved.ProcessLocator, Kind: runtime.Gone, At: time.Now()}); err != nil {
				t.Fatal(err)
			}
			var execution report.LaunchExecution
			if !testwait.Holds(time.Second, 10*time.Millisecond, func() bool {
				select {
				case execution = <-sent:
					return true
				default:
					return false
				}
			}) {
				var queued, attempts int
				err := st.Pool().QueryRow(ctx, `select count(*), coalesce(max(attempts), 0) from outbox where kind = $1 and issue = $2`,
					taskExecutionKind, custodyTestIssue).Scan(&queued, &attempts)
				t.Fatalf("Dispatch received no execution of %s within a second of its recorded end, with the outbox sweep an hour away: "+
					"%d rows queued for %s, %d attempts (%v)", key.Issue, queued, custodyTestIssue, attempts, err)
			}
			ended := execution.EndedAt != nil
			if row.source != custodyTestIssue {
				ended = execution.ScopeEnd != nil && execution.ScopeEnd.Kind == report.TaskScopeStopped && execution.ScopeEnd.Session == c.Session
			}
			if execution.BindingID != saved.BindingID || execution.TeamRun != take.TeamRun || !ended {
				t.Fatalf("Dispatch received the execution %+v, want the end of binding %s of team run %s", execution, saved.BindingID, take.TeamRun)
			}
		})
	}
}

type executionRequest struct {
	Path, Binding, Team, Model string
	Scope                      report.TaskScopeEnd
}

type configuredExecutionSpecs struct{}

func (configuredExecutionSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Model: "configured/not-observed"}, nil
}

func readyExecutionWorker(t *testing.T, r *issueRig, epoch uint64, name string) (claim.Token, *supervise.Machine, *fake.Conn) {
	t.Helper()
	ctx := t.Context()
	worker, err := claim.AgentToken(r.project, custodyTestIssue, claim.Agent(name))
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(worker, conn)
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	generation, session := m.Claim().Generation, "ses-"+name
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: worker, Generation: generation, Session: session,
			SessionFile: "/sessions/" + name + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: worker, Generation: generation, Session: session},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("authenticate worker %s: %v", name, err)
		}
	}
	return worker, m, conn
}

func executionAnswer(t *testing.T, m *supervise.Machine, worker claim.Token, generation, sequence uint64, model string) {
	t.Helper()
	if err := m.Handle(t.Context(), supervise.StreamAnswered{Claim: worker, Model: model, Generation: generation, ConnSequence: sequence}); err != nil {
		t.Fatal(err)
	}
}

func assertExecutionCount(t *testing.T, st *store.Store, want int) {
	t.Helper()
	var count, local int
	err := st.Pool().QueryRow(t.Context(), `select count(*), count(*) filter (where issue = $2) from outbox where kind = $1`, taskExecutionKind, custodyTestIssue).Scan(&count, &local)
	if err != nil || count != want || local != want {
		t.Fatalf("durable observations = %d, %d routed to executing team, err %v; want %d", count, local, err, want)
	}
}

func TestNativeSessionReuseChecksPlacementAndOutsideCustodyIndependently(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-72"
	const team = "current-team"
	worker := claim.Token("legion-legion-legion-72-implementer")
	locator := runtime.Locator{Claim: worker, Incarnation: "same-process"}
	claimState := supervise.Claim{Issue: issue, Token: worker, Session: "same-session", Generation: 3, Locator: &locator}
	identity := claim.TaskLaunch{Issue: issue, Task: "build", Attempt: "exact-attempt", Launch: 1}
	held := store.SavedTaskLaunch{TaskLaunch: identity, Claim: worker, Session: claimState.Session,
		TeamRun: team, ProcessGeneration: claimState.Generation, ProcessLocator: &locator}
	place := &report.Placement{Workspace: "worktree", PlaceKey: issue + "/build", Repository: "example-org/source"}
	attempt := dispatch.WorkflowAttempt{ID: identity.Attempt, TaskKey: identity.Task,
		Launches: []dispatch.WorkflowLaunch{{Number: identity.Launch, Session: claimState.Session, Placement: place}}}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{attempt}}
	if !taskSessionOwnsLaunch(claimState, held, team) || !taskSessionPlacementMatches(snapshot, claimState.Tree, claimState, []store.SavedTaskLaunch{held}, held, attempt, place.Repository) {
		t.Fatal("the matching bound process cannot be reused")
	}
	if taskSessionOwnsLaunch(claimState, held, "different-team") {
		t.Fatal("the same physical workspace let a different team reuse the launch")
	}
	newAttempt := dispatch.WorkflowAttempt{ID: "another-attempt", TaskKey: "check", Launches: []dispatch.WorkflowLaunch{{
		Number: 1, Placement: &report.Placement{Workspace: "worktree", PlaceKey: issue + "/check", Repository: place.Repository},
	}}}
	snapshot.Attempts = append(snapshot.Attempts, newAttempt)
	wanted := held
	wanted.Attempt = newAttempt.ID
	wanted.Task = newAttempt.TaskKey
	if !taskSessionOwnsLaunch(claimState, wanted, team) {
		t.Fatal("the placement test did not hold the owner and process fixed")
	}
	if taskSessionPlacementMatches(snapshot, claimState.Tree, claimState, []store.SavedTaskLaunch{held}, wanted, newAttempt, place.Repository) {
		t.Fatal("the same holder reused a process in a different physical workspace")
	}
	newAttempt.Launches[0].Placement = &report.Placement{
		Workspace: place.Workspace, PlaceKey: place.PlaceKey, Repository: "example-org/other",
	}
	snapshot.Attempts[1] = newAttempt
	if !taskSessionOwnsLaunch(claimState, wanted, team) {
		t.Fatal("the repository control must keep the owner and process fixed")
	}
	if taskSessionPlacementMatches(snapshot, claimState.Tree, claimState, []store.SavedTaskLaunch{held}, wanted, newAttempt, "example-org/other") {
		t.Fatal("the same holder and placement key reused a process in a different repository")
	}
}

func TestArchitectSessionReuseRequiresItsRecordedRepository(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-72"
	repository, err := ghrepo.Parse("test repository", "example-org/source")
	if err != nil {
		t.Fatal(err)
	}
	state := supervise.Claim{Issue: issue, Role: claim.RoleArchitect, WorkingRepository: &repository}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue}
	var launch store.SavedTaskLaunch
	var attempt dispatch.WorkflowAttempt
	if !taskSessionPlacementMatches(snapshot, state.Tree, state, nil, launch, attempt, "EXAMPLE-ORG/SOURCE") {
		t.Fatal("the architect could not reuse the issue workspace for its recorded repository")
	}
	if taskSessionPlacementMatches(snapshot, state.Tree, state, nil, launch, attempt, "example-org/other") {
		t.Fatal("the architect reused its workspace for a different repository")
	}
	state.WorkingRepository = nil
	if taskSessionPlacementMatches(snapshot, state.Tree, state, nil, launch, attempt, "example-org/source") {
		t.Fatal("an architect with no recorded repository reused its session for a repository-bound task")
	}
}
