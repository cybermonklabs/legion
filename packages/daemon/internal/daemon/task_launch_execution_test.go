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
	return readyExecutionWorkerOn(t, r, custodyTestIssue, name)
}

// readyExecutionWorkerOn starts an implementer named name on issue, an issue of the tree of
// custodyTestIssue, and brings its session to ready.
func readyExecutionWorkerOn(t *testing.T, r *issueRig, issue, name string) (claim.Token, *supervise.Machine, *fake.Conn) {
	t.Helper()
	ctx := t.Context()
	worker, err := claim.AgentToken(r.project, issue, claim.Agent(name))
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project,
		Issue: issue, Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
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

func TestATaskLaunchThatEndsBeforeItsSessionIsEndedInDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		session    string
		inDispatch bool
		want       bool
	}{
		{name: "its process stopped before a session", inDispatch: true, want: true},
		{name: "control: Dispatch holds no such launch"},
		{name: "control: a launch with a session", session: "ses-held", inDispatch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			team, err := st.ReserveTaskTake(ctx, custodyTestIssue, "@plan", 1)
			if err != nil {
				t.Fatal(err)
			}
			worker, err := claim.NewToken("legion", custodyTestIssue, claim.RolePlanner)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: worker, Issue: custodyTestIssue, Project: "legion",
				Tree: custodyTestIssue, Role: claim.RolePlanner, State: supervise.StateQueued}); err != nil {
				t.Fatal(err)
			}
			key := claim.TaskLaunch{Issue: custodyTestIssue, Task: "default/planner", Attempt: custodyTestAttempt, Launch: 1}
			saved, err := st.ReserveTaskLaunch(ctx, key, team.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			locator := runtime.Locator{Runtime: "fake", Claim: worker, Incarnation: "7:1"}
			if _, err := st.Pool().Exec(ctx, `update task_agent_launches set process_generation = 1, process_locator = $2::jsonb, session = $3
				where binding_id = $1::uuid`, saved.BindingID, locator, tc.session); err != nil {
				t.Fatal(err)
			}
			started, err := st.ReadTaskLaunch(ctx, key, team.TeamRun)
			if err != nil {
				t.Fatal(err)
			}
			ended := time.Now().UTC().Truncate(time.Microsecond)
			if err := st.RecordObservedTaskExit(ctx, started, runtime.Observation{Kind: runtime.NotRecordedProcess, At: ended, Locator: locator}); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				asked = append(asked, req.Method+" "+req.URL.String())
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(server.Close)
			work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: dispatch.New(server.URL, 1, server.Client().Transport),
				dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
			if tc.inDispatch {
				snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: key.Attempt, Task: "planner", TaskKey: key.Task, TeamRun: team.TeamRun,
					TeamProject: "LEGION", Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: tc.session, BindingID: saved.BindingID}}}}
			}
			for range 2 {
				if err := work.settleTaskDeliveries(ctx, snapshot); err != nil {
					t.Fatal(err)
				}
			}
			mu.Lock()
			calls := slices.Clone(asked)
			mu.Unlock()
			var payloads []string
			rows, err := st.Pool().Query(ctx, `select payload::text from outbox where kind = $1 and issue = $2`, taskExecutionKind, custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var payload string
				if err := rows.Scan(&payload); err != nil {
					t.Fatal(err)
				}
				payloads = append(payloads, payload)
			}
			if rows.Close(); rows.Err() != nil {
				t.Fatal(rows.Err())
			}
			after, err := st.ReadTaskLaunch(ctx, key, team.TeamRun)
			if err != nil {
				t.Fatal(err)
			}
			if len(calls) != 0 {
				t.Fatalf("the daemon asked Dispatch for %q, want no call: the outbox sends the end", calls)
			}
			if !tc.want {
				if len(payloads) != 0 || after.ExecutionEndedAt != nil {
					t.Fatalf("the daemon sent %v for the launch, end sent %v; want nothing", payloads, after.ExecutionEndedAt)
				}
				return
			}
			if len(payloads) != 1 {
				t.Fatalf("the daemon queued %d ends of the launch, want 1: %v", len(payloads), payloads)
			}
			var sent struct {
				SourceIssue string                 `json:"sourceIssue"`
				Attempt     string                 `json:"attempt"`
				Launch      uint64                 `json:"launch"`
				Execution   report.LaunchExecution `json:"execution"`
			}
			if err := json.Unmarshal([]byte(payloads[0]), &sent); err != nil {
				t.Fatal(err)
			}
			if sent.SourceIssue != key.Issue || sent.Attempt != key.Attempt || sent.Launch != key.Launch || sent.Execution.BindingID != saved.BindingID ||
				sent.Execution.TeamRun != team.TeamRun || sent.Execution.EndedAt == nil || !sent.Execution.EndedAt.Equal(ended) ||
				sent.Execution.ExecutionModel != nil || sent.Execution.ScopeEnd != nil {
				t.Fatalf("the daemon queued %+v, want the end %s of launch 1 of %s bound %s", sent, ended, key.Attempt, saved.BindingID)
			}
			if after.ExecutionEndedAt == nil || !after.ExecutionEndedAt.Equal(ended) {
				t.Fatalf("the launch holds the sent end %v, want %s", after.ExecutionEndedAt, ended)
			}
		})
	}
}
