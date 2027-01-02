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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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

type localOwnerAloneTask struct {
	st        *store.Store
	rig       *issueRig
	member    record.Issue
	work      *workflowRuntime
	client    *localOwnerAloneLaunchClient
	slot      dispatch.WorkflowTaskSlot
	attempt   dispatch.WorkflowAttempt
	architect claim.Token
	team      string
}

func newLocalOwnerAloneTask(t *testing.T, client *localOwnerAloneLaunchClient) localOwnerAloneTask {
	t.Helper()
	ctx := t.Context()
	const project, root, child, repository = "LEGION", "LEGION-208", custodyTestIssue, "acme/widgets"
	st := openOutboxStore(t, isolatedOutboxPool(t))
	rig := newIssueRig(t)
	records := record.NewStore()
	parent := record.Issue{Key: root, Project: project, Tree: root, Title: "Parent work",
		Repo: repository, DefaultBranch: "main", GitHubRepo: repository, HandedOver: true,
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1}
	member := parent
	member.Key, member.Parent, member.Title, member.Rank = child, &parent.Key, "Child work", "B"
	putOutboxIssue(t, st.Pool(), records, parent)
	putOutboxIssue(t, st.Pool(), records, member)
	holdSlot(t, st.Pool(), root, child)
	openTree(t, st.Pool(), rig.project, root)

	engine := workflow.New(records, workflow.Config{Project: project}, quietLogger(), workflowtest.Core)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := records.PutAssignments(ctx, tx, child, []record.Assignment{{
			Experiment: "planning", Unit: "issue", Variant: "c", Mode: "on", Plan: "owner-alone",
		}}); err != nil {
			return err
		}
		return engine.StartAdmittedChildArchitect(ctx, tx, member)
	}); err != nil {
		t.Fatalf("queue the child architect's first start and record the child's assignment: %v", err)
	}
	architect := mustClaimToken(t, child, claim.RoleArchitect)
	if _, found, err := st.ReadClaim(ctx, architect); err != nil || found {
		t.Fatalf("the first architect row must still await creation of %s: found %t, error %v", architect, found, err)
	}

	client.snapshot = dispatch.WorkflowSnapshot{
		Issue: child, Project: project, Revision: 2, Open: true, Status: member.Status, Labeled: true, Repository: new(repository),
		Parent: &dispatch.WorkflowTaskReference{Issue: root}, Admission: dispatch.WorkflowAdmission{Eligible: true},
		Approval: dispatch.WorkflowApprovalBasis{Approved: true},
	}
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, dispatch: client, dispatchProject: project,
		projectID: rig.project, outbox: &outbox{supervisor: rig.sup}, engine: engine, log: quietLogger(),
		taskIssues: &taskIssueQueue{client: client}}
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.CheckProcessStart = work.checkArchitectProcessStart
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	if err := work.selectDefaultTaskPlan(ctx, client, client.snapshot, member.Generation, nil, false); err != nil {
		t.Fatalf("select the child's default plan before its architect holds a claim: %v", err)
	}
	plan := client.snapshot.Plan
	if plan == nil || plan.Group != "owner-alone" || len(plan.Tasks) == 0 {
		t.Fatalf("the child has no selected owner-alone work: %+v", plan)
	}
	definition := plan.Tasks[0]
	const taskKey, readiness = "default/implementer", 3
	take, err := st.ReserveTaskTake(ctx, child, taskKey, readiness)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client.team, client.acceptedRevision = take.TeamRun, readiness
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, Task: definition.ID, TaskKey: taskKey,
		TeamRun: take.TeamRun, TeamProject: project, Current: true, PlanID: plan.ID, Definition: definition}
	slot := dispatch.WorkflowTaskSlot{ID: definition.ID, Key: taskKey, Role: definition.Role,
		Attempt: attempt.ID, TeamRun: take.TeamRun, LaunchReady: true, ReadinessRevision: readiness}
	client.snapshot.Attempts = []dispatch.WorkflowAttempt{attempt}
	client.snapshot.Tasks = []dispatch.WorkflowTaskSlot{slot}
	return localOwnerAloneTask{st: st, rig: rig, member: member, work: work, client: client, slot: slot, attempt: attempt,
		architect: architect, team: take.TeamRun}
}

func TestFirstLocalOwnerAloneTaskStartsTheChildArchitectInItsParentTree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	task := newLocalOwnerAloneTask(t, &localOwnerAloneLaunchClient{})
	st, rig, member, client, slot, attempt, architect := task.st, task.rig, task.member, task.client, task.slot, task.attempt, task.architect
	if err := task.work.launchSelectedTask(ctx, client.snapshot, slot); err != nil {
		t.Fatalf("launch the accepted local task through the native custody checks: %v", err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, member.Key, slot.Key, attempt.ID)
	if err != nil || !found || launch.Claim != architect || launch.TeamRun != task.team ||
		launch.BindingID == "" || launch.ProcessGeneration == 0 || launch.EndedAt != nil {
		t.Fatalf("the accepted task did not bind a process to the child's canonical architect %s: %+v, found %t, error %v", architect, launch, found, err)
	}
	worker, found, err := st.ReadClaim(ctx, architect)
	if err != nil || !found || worker.Issue != member.Key || worker.Role != claim.RoleArchitect || worker.Locator == nil ||
		worker.Generation != launch.ProcessGeneration {
		t.Fatalf("read the bound canonical child architect: %+v, found %t, error %v", worker, found, err)
	}
	if held, err := st.TaskProcessHeld(ctx, worker); err != nil || !held {
		t.Fatalf("the child architect's started process lacks exact task custody: held %t, error %v", held, err)
	}
	spawns := rig.rt.CallsOf("Spawn")
	if len(spawns) != 1 || spawns[0].Spec.Claim != architect || spawns[0].Spec.Generation != worker.Generation {
		t.Fatalf("the accepted task did not start exactly the recorded child architect process: %+v", spawns)
	}
	if worker.Tree != member.Tree || spawns[0].Spec.Tree != member.Tree {
		t.Fatalf("child architect %s uses tree %s in its claim and %s at process start, want its issue's tree %s",
			architect, worker.Tree, spawns[0].Spec.Tree, member.Tree)
	}
}

type unstartedOwnerLaunchClient struct {
	localOwnerAloneLaunchClient
	dispatch.RunReports
	retired       []uint64
	mismatched    []uint64
	retirementErr error
}

func (c *unstartedOwnerLaunchClient) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if issue != c.snapshot.Issue || attempt != custodyTestAttempt {
		return report.Retirement{}, fmt.Errorf("unexpected retirement of %s attempt %s launch %d", issue, attempt, number)
	}
	if c.retirementErr != nil {
		return report.Retirement{}, c.retirementErr
	}
	c.retired = append(c.retired, number)
	return report.Retirement{}, nil
}

func (c *unstartedOwnerLaunchClient) EndTaskCheckoutMismatch(_ context.Context, launch claim.TaskLaunch, _ claim.TaskLaunchProof) (report.Retirement, error) {
	c.mismatched = append(c.mismatched, launch.Launch)
	return report.Retirement{}, nil
}

func TestAFailedChildArchitectsUnstartedTaskLaunchIsRetiredAsAnEndedLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		ownTree bool
	}{{name: "the parent's tree"}, {name: "the child's own tree, as an earlier daemon wrote it", ownTree: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			retireUnstartedChildArchitectLaunch(t, tc.ownTree, false)
			t.Run("the roster replays after Dispatch retirement fails", func(t *testing.T) {
				retireUnstartedChildArchitectLaunch(t, tc.ownTree, true)
			})
		})
	}
}

func retireUnstartedChildArchitectLaunch(t *testing.T, ownTree, replay bool) {
	ctx := t.Context()
	client := &unstartedOwnerLaunchClient{}
	task := newLocalOwnerAloneTask(t, &client.localOwnerAloneLaunchClient)
	task.work.dispatch, task.work.taskIssues = client, &taskIssueQueue{client: client}
	refusal := &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 1 << 22, Frame: 1 << 23}
	task.rig.rt.ScriptSpawn(fake.SpawnResult{Err: refusal})
	var tooLarge *runtime.PromptTooLarge
	if err := task.work.launchSelectedTask(ctx, client.snapshot, task.slot); !errors.As(err, &tooLarge) {
		t.Fatalf("the unstarted task launch returned %v, want the prompt refusal", err)
	}
	failed, found, err := task.st.ReadClaim(ctx, task.architect)
	if err != nil || !found || failed.Locator != nil {
		t.Fatalf("the child architect after its refused launch = %+v, found %t, error %v, want its claim without a process", failed, found, err)
	}
	launch, found, err := task.st.LatestTaskLaunch(ctx, task.member.Key, task.slot.Key, task.attempt.ID)
	if err != nil || !found || launch.EndedAt != nil || launch.ProcessLocator != nil || launch.Session != "" {
		t.Fatalf("the refused task launch = %+v, found %t, error %v, want an open launch whose process never started", launch, found, err)
	}
	// An earlier daemon could leave this refused launch open and its architect terminally failed.
	// A fresh supervisor reads that stored state on the next roster pass.
	failed.State, failed.FailedAt = supervise.StateFailed, time.Now().UTC()
	failed.Failure, failed.FailureCause = refusal.Error(), supervise.CauseLaunchRefused
	if ownTree {
		failed.Tree = task.member.Key
	}
	if _, err := task.st.PutClaim(ctx, failed); err != nil {
		t.Fatalf("record the older daemon's failed architect claim: %v", err)
	}
	runRoster := func() error {
		restarted, _ := newOutboxSupervisor(t, task.rig.project, t.TempDir())
		restarted.store, restarted.deps.Store = task.st, task.st
		restarted.deps.Runtime = task.rig.rt
		restarted.deps.CheckProcessStart = task.work.checkArchitectProcessStart
		restarted.deps.TaskClaim, restarted.deps.TaskProcessHeld = task.st.HasTaskClaim, task.st.TaskProcessHeld
		task.work.outbox.supervisor = restarted
		return task.work.launchSelectedTask(ctx, client.snapshot, task.slot)
	}
	if replay {
		unavailable := errors.New("Dispatch unavailable during retirement")
		client.retirementErr = unavailable
		if err := runRoster(); !errors.Is(err, unavailable) {
			t.Fatalf("the first roster pass returned %v, want the retirement error", err)
		}
		ended, found, err := task.st.LatestTaskLaunch(ctx, task.member.Key, task.slot.Key, task.attempt.ID)
		if err != nil || !found || ended.TaskLaunch != launch.TaskLaunch || ended.EndedAt == nil {
			t.Fatalf("after the retirement error: launch %+v, found %t, error %v, want the original launch recorded as ended", ended, found, err)
		}
		client.retirementErr = nil
	}
	if err := runRoster(); err != nil {
		t.Fatalf("the roster pass over the failed child architect's task: %v", err)
	}
	if !slices.Equal(client.retired, []uint64{launch.Launch}) || len(client.mismatched) != 0 {
		t.Fatalf("Dispatch was told retirements %v and checkout mismatches %v, want launch %d retired as an ended launch and no checkout mismatch",
			client.retired, client.mismatched, launch.Launch)
	}
}

type localOwnerAloneLaunchClient struct {
	taskConfirmationTestClient
	snapshot dispatch.WorkflowSnapshot
}

func (c *localOwnerAloneLaunchClient) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != c.snapshot.Issue {
		return c.taskConfirmationTestClient.WorkflowSnapshot(ctx, issue)
	}
	return c.snapshot, nil
}

func (c *localOwnerAloneLaunchClient) PutTaskPlan(_ context.Context, issue, id string, plan dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	if issue != c.snapshot.Issue || plan.PlanAttempt != "" || plan.ArchitectSession != "" {
		return dispatch.WorkflowPlan{}, fmt.Errorf("unexpected default plan authority for %s: plan attempt %q, architect session %q", issue, plan.PlanAttempt, plan.ArchitectSession)
	}
	selected := dispatch.WorkflowPlan{ID: id, Generation: int64(plan.Generation), Source: plan.Source, Group: plan.Group, Tasks: plan.Tasks}
	c.snapshot.Plan = &selected
	return selected, nil
}

func (*localOwnerAloneLaunchClient) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, errors.New("unexpected outside task grant read for the local task")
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
