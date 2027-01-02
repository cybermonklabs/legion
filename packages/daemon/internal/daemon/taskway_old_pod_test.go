package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	oldPodStartLine = "the launcher of this pod is too old to run the role's program"
	anotherModel    = "a-model-that-the-session-does-not-have"
)

type launcherPods struct {
	*fake.Runtime
	registry *taskway.Registry

	mu       sync.Mutex
	pod      string
	programs []string
	image    []string
}

func (p *launcherPods) replacePod(name string, programs ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pod, p.programs = name, programs
}

func (p *launcherPods) PodLacksProgram(_ claim.Token, program string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pod == "" || slices.Contains(p.programs, program) {
		return "", false
	}
	return p.pod, true
}

func (p *launcherPods) order(spec runtime.SpawnSpec) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pod == "" {
		p.pod, p.programs = "pod-of-the-image", p.image
	}
	if spec.AgentProgram == "" {
		return nil
	}
	if !slices.Contains(p.programs, spec.AgentProgram) {
		return runtime.NoProcessStarted(errors.Join(supervise.ErrLaunchWaits, runtime.ErrProgramMissing))
	}
	p.registry.Ordered(spec.Claim, taskway.Run{Generation: spec.Generation, PodUID: p.pod})
	return nil
}

func (p *launcherPods) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := p.order(spec); err != nil {
		return runtime.Locator{}, err
	}
	return p.Runtime.Spawn(ctx, spec)
}

func (p *launcherPods) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := p.order(spec); err != nil {
		return runtime.Locator{}, err
	}
	return p.Runtime.Resume(ctx, prev, spec)
}

type launcherConnections struct {
	agentProgramRuntime
	pods     *launcherPods
	identity *fake.Conn
}

func (c launcherConnections) AgentConnection(_ claim.Token, podUID string, _ uint64) (uint64, bool) {
	c.pods.mu.Lock()
	defer c.pods.mu.Unlock()
	return 1, podUID == c.pods.pod
}

func (c launcherConnections) AgentPodToken(ctx context.Context, _ claim.Token, _ string, _ uint64) (string, error) {
	return c.identity.AgentSecretsToken(ctx)
}

type oldPodBoard struct {
	*taskwayRelaunchBoard
	confirming func()
	bindings   []report.Binding
	loseReply  bool
	lostLaunch *dispatch.WorkflowLaunch
}

func (b *oldPodBoard) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, input report.Binding) (report.Confirmation, error) {
	b.bindings = append(b.bindings, input)
	if confirming := b.confirming; confirming != nil {
		b.confirming = nil
		confirming()
	}
	confirmed, err := b.taskwayRelaunchBoard.ConfirmTaskLaunch(ctx, issue, attempt, number, input)
	if err == nil && b.loseReply && input.Session != "" {
		b.loseReply = false
		b.lostLaunch = &dispatch.WorkflowLaunch{Number: number, Session: input.Session, BindingID: input.BindingID,
			WorkerKeyBound: input.WorkerKey != nil, Placement: confirmed.Placement, ReportWriteRoute: confirmed.ReportWriteRoute}
		return report.Confirmation{}, io.ErrUnexpectedEOF
	}
	return confirmed, err
}

type oldPodRig struct {
	*issueRig
	st       *store.Store
	pods     *launcherPods
	conn     *fake.Conn
	token    claim.Token
	machine  *supervise.Machine
	board    *oldPodBoard
	w        *workflowRuntime
	task     string
	attempt  string
	team     string
	earlier  []dispatch.WorkflowAttempt
	model    string
	logs     *testlog.Buffer
	holdSend atomic.Bool
}

func onClaudeCode(claim.Role) runtime.Backend { return runtime.BackendClaude }

func everyRoleOnClaudeCode(claim.Role) string { return shimwire.AgentProgramClaudeCode }

func newOldPodRig(t *testing.T, moves bool) *oldPodRig {
	t.Helper()
	return newOldPodRigOn(t, moves, onClaudeCode)
}

func newOldPodRigOn(t *testing.T, moves bool, backendFor func(claim.Role) runtime.Backend) *oldPodRig {
	t.Helper()
	return newOldPodRigWithRegistrar(t, moves, backendFor, nil, nil)
}

func newOldPodRigWithRegistrar(t *testing.T, moves bool, backendFor func(claim.Role) runtime.Backend, registrar supervise.Registrar, clock supervise.Clock) *oldPodRig {
	t.Helper()
	ctx := t.Context()
	r := &oldPodRig{issueRig: newIssueRig(t), st: taskCustodyTestStore(t), conn: fake.NewConn(), logs: &testlog.Buffer{},
		token: mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)}
	log := slog.New(slog.NewTextHandler(r.logs, nil))
	registry, runs := taskway.NewRegistry(), newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, r.sup.post, r.st, time.Now, quietLogger())
	r.pods = &launcherPods{Runtime: r.rt, registry: registry}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	command, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	role := func(claim.Role) bool { return moves }
	programOf := agentPrograms(role, backendFor)
	deps := &r.sup.deps
	r.sup.store, deps.Store = r.st, r.st
	deps.Runtime, deps.Conns = r.pods, taskway.Conns(r.conns, registry, launcherConnections{pods: r.pods, identity: r.conn})
	deps.TaskClaim, deps.TaskProcessHeld = r.st.HasTaskClaim, r.st.TaskProcessHeld
	deps.ProjectReleaseHolds = r.holdSend.Load
	deps.AgentRun = runs.ordered
	deps.TaskByCommand = taskByCommand(programOf, r.pods, runs)
	deps.TaskWorkerKeyReady = runs.readsIssuesOf
	if clock != nil {
		deps.Clock, deps.Timeouts.Probe = clock, time.Hour
	}
	if registrar != nil {
		deps.Secrets, deps.Registrar = enrollsEveryPod{}, registrar
	}
	deps.Specs = taskLeftSpecs{repository: ghrepo.MustParse("acme/widgets"), Specs: specs{
		stateDir: t.TempDir(), project: r.project, prompts: composer, commandPrompts: command, appOwners: noAppOwners, log: log,
		agentRole: role, agentRun: runs.ordered, backendFor: backendFor,
		runtime: r.pods, oldPods: &sync.Map{}, models: []string{anotherModel},
	}}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	r.machine, _, err = createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: r.token, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	r.conns.Register(r.token, r.conn)
	r.board = &oldPodBoard{taskwayRelaunchBoard: &taskwayRelaunchBoard{store: r.st, texts: map[claim.TaskLaunch]*report.SavedTaskText{}}}
	r.w = &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, dispatch: r.board, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, agentRuns: runs, agentProgramOf: programOf, log: log}
	r.w.taskIssues = &taskIssueQueue{work: r.w}
	r.reserves("build", custodyTestAttempt)
	return r
}

// reserves makes attempt of task the one that the worker gets next. Dispatch has accepted the report of the one
// before it.
func (r *oldPodRig) reserves(task, attempt string) {
	r.t.Helper()
	ctx := r.t.Context()
	if r.task != "" {
		reported, launch := r.current(), r.launch()
		reported.Report = &report.Receipt{ID: "report-of-" + r.task, Issue: custodyTestIssue, Run: r.attempt,
			Launch: launch.Launch, Session: launch.Session, Status: report.Accepted}
		r.earlier = append(r.earlier, reported)
	}
	take, err := r.st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(ctx, take, attempt); err != nil {
		r.t.Fatal(err)
	}
	r.task, r.attempt, r.team, r.board.task, r.board.lostLaunch = task, attempt, take.TeamRun, task, nil
	if _, err := r.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: task, Attempt: attempt, Launch: 1}, r.team, r.token); err != nil {
		r.t.Fatal(err)
	}
}

func (r *oldPodRig) launch() store.SavedTaskLaunch {
	r.t.Helper()
	launch, found, err := r.st.LatestTaskLaunch(r.t.Context(), custodyTestIssue, r.task, r.attempt)
	if err != nil || !found {
		r.t.Fatalf("read the task's latest launch: found %t, %v", found, err)
	}
	return launch
}

func (r *oldPodRig) pass() {
	r.t.Helper()
	if err := r.reconcileLaunch(); err != nil {
		r.t.Fatal(err)
	}
}

// current is the attempt of the task as Dispatch shows it.
func (r *oldPodRig) current() dispatch.WorkflowAttempt {
	r.t.Helper()
	attempt := dispatch.WorkflowAttempt{ID: r.attempt, TaskKey: r.task, TeamRun: r.team, Current: true,
		Definition: dispatch.WorkflowTask{ID: r.task, Role: "implementer", Repository: "acme/widgets", Model: r.model}}
	for number := uint64(1); number <= r.launch().Launch; number++ {
		saved, err := r.st.ReadTaskLaunch(r.t.Context(), claim.TaskLaunch{Issue: custodyTestIssue, Task: r.task, Attempt: r.attempt, Launch: number}, r.team)
		if err != nil {
			r.t.Fatal(err)
		}
		if saved.Session != "" {
			attempt.Launches = append(attempt.Launches, dispatch.WorkflowLaunch{Number: number, Session: saved.Session,
				Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: "acme/widgets"}})
		}
	}
	if lost := r.board.lostLaunch; lost != nil && !slices.Contains(r.board.retired, lost.Number) {
		attempt.Launches = append(attempt.Launches, *lost)
	}
	return attempt
}

func (r *oldPodRig) reconcileLaunch() error {
	r.t.Helper()
	attempt := r.current()
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: append(slices.Clone(r.earlier), attempt)}
	slot := dispatch.WorkflowTaskSlot{Key: r.task, TeamRun: r.team, Attempt: r.attempt, LaunchReady: true, ReadinessRevision: 6}
	return r.w.runSelectedTask(r.t.Context(), r.board, snapshot, slot, attempt)
}

func (r *oldPodRig) handle(events ...supervise.Event) {
	r.t.Helper()
	for _, event := range events {
		if err := r.machine.Handle(r.t.Context(), event); err != nil {
			r.t.Fatalf("handle %T: %v", event, err)
		}
	}
}

func (r *oldPodRig) readyThenPass() {
	r.t.Helper()
	r.sayReady(r.token, r.machine)
	r.pass()
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

func (r *oldPodRig) dies() {
	r.t.Helper()
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	r.handle(supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *r.machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
}

func (r *oldPodRig) takesTheTask() {
	r.t.Helper()
	pending := r.machine.Claim().Pending
	if pending == nil {
		r.t.Fatal("the process holds no delivery to take")
	}
	r.handle(supervise.StreamTurnStart{Claim: r.token, DeliveryID: pending.ID},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: pending.ID, AgentInvoked: true})
}

func (r *oldPodRig) wantStarts(programs ...string) {
	r.t.Helper()
	var got []string
	for _, call := range r.rt.Calls() {
		if call.Method == "Spawn" || call.Method == "Resume" {
			got = append(got, call.Spec.AgentProgram)
		}
	}
	if !slices.Equal(got, programs) {
		r.t.Fatalf("the processes started with the agent programs %q, want %q", got, programs)
	}
}

func (r *oldPodRig) wantUncharged() {
	r.t.Helper()
	if c := r.machine.Claim(); c.Budgets.LaunchFailures != 0 || c.LastStartFailure != "" || supervise.IsGone(c.State) {
		r.t.Fatalf("the claim is %s with %d failed launches and the last failure %q, want none charged", c.State, c.Budgets.LaunchFailures, c.LastStartFailure)
	}
}

func (r *oldPodRig) wantNextPassSoon() {
	r.t.Helper()
	queue := r.w.taskIssues
	queue.mu.Lock()
	defer queue.mu.Unlock()
	_, owed := queue.retryReads[custodyTestIssue]
	_, soon := queue.soon.Load(custodyTestIssue)
	if !owed || !soon {
		r.t.Errorf("the refused start owes its issue a pass %t, soon %t, want both", owed, soon)
	}
	delete(queue.retryReads, custodyTestIssue)
}

func (r *oldPodRig) wantTask(prompted int, bound ...uint64) {
	r.t.Helper()
	var launches []uint64
	for launch := range r.board.texts {
		launches = append(launches, launch.Launch)
	}
	slices.Sort(launches)
	if prompts := r.conn.Prompts(); len(prompts) != prompted || !slices.Equal(launches, bound) {
		r.t.Fatalf("the agent was prompted %d times and the task's text is bound to the launches %v, want %d prompts and %v: %+v",
			len(prompts), launches, prompted, bound, prompts)
	}
}

const oldWay, newWay = "", shimwire.AgentProgramClaudeCode

func TestARoleMovesInItsConversationWithItsFirstStartInAPodThatRunsItsProgram(t *testing.T) {
	t.Parallel()
	r := newOldPodRig(t, true)
	r.pods.replacePod("pod-old")
	r.pass()
	r.wantStarts(oldWay)
	r.wantUncharged()
	r.readyThenPass()
	r.wantTask(1)
	r.takesTheTask()
	session := r.machine.Claim().Session

	r.pods.replacePod("pod-new", newWay)
	r.dies()
	r.pass()
	r.wantStarts(oldWay, newWay)
	r.wantUncharged()
	resumed := r.rt.CallsOf("Resume")
	if len(resumed) != 1 || resumed[0].Spec.ResumeSessionID != session {
		t.Fatalf("the start in the new pod resumed %+v, want the conversation %s", resumed, session)
	}
	r.readyThenPass()
	r.wantTask(1, 2)
	if c, launch := r.machine.Claim(), r.launch(); c.Session != session || c.Pending != nil || launch.Launch != 2 || launch.Session != session {
		t.Fatalf("the moved role holds session %s, delivery %+v and launch %+v, want launch 2 in session %s with no delivery",
			c.Session, c.Pending, launch, session)
	}
}

func TestAnOhMyPiImplementerGoesTheOldWayInAPodThatRunsOnlyClaudeCode(t *testing.T) {
	t.Parallel()
	r := newOldPodRigOn(t, true, func(claim.Role) runtime.Backend { return runtime.BackendOmp })
	r.pods.replacePod("pod-old", shimwire.AgentProgramClaudeCode)
	r.pass()
	r.wantStarts(oldWay)
	r.wantUncharged()
	if logs := r.logs.String(); !strings.Contains(logs, oldPodStartLine) || !strings.Contains(logs, "program="+shimwire.AgentProgramOhMyPi) {
		t.Errorf("the start in the old pod is not logged as one that waits for a pod that runs %s:\n%s", shimwire.AgentProgramOhMyPi, logs)
	}
	r.readyThenPass()
	r.wantTask(1)
	r.takesTheTask()
	session := r.machine.Claim().Session

	r.pods.replacePod("pod-new", shimwire.AgentProgramOhMyPi)
	r.dies()
	r.pass()
	r.wantStarts(oldWay, shimwire.AgentProgramOhMyPi)
	r.wantUncharged()
	if resumed := r.rt.CallsOf("Resume"); len(resumed) != 1 || resumed[0].Spec.ResumeSessionID != session {
		t.Fatalf("the start in the new pod resumed %+v, want the conversation %s", resumed, session)
	}
	r.readyThenPass()
	r.wantTask(1, 2)
}

func TestARoleStartsItsProgramWhereItsIssueHasNoPod(t *testing.T) {
	t.Parallel()
	r := newOldPodRig(t, true)
	r.pods.image = []string{newWay}
	r.pass()
	r.wantStarts(newWay)
	r.readyThenPass()
	r.wantTask(0, 1)
	if logs := r.logs.String(); strings.Contains(logs, oldPodStartLine) {
		t.Errorf("a start that made its pod is logged as one in an older pod:\n%s", logs)
	}
}

func TestAConvertedPodBindsTheBrokerConfirmedLoginOnItsFirstTaskLaunch(t *testing.T) {
	t.Parallel()
	clock := newWaveClock()
	broker := &expiringBroker{t: t, clock: clock}
	server := httptest.NewServer(broker)
	defer server.Close()
	r := newOldPodRigWithRegistrar(t, true, onClaudeCode, testWorkerRegistrar(t, server), nil)
	worker, expectedKey := r.startConvertedTaskWorker(r.pass)
	testwait.Eventually(t, "the launcher's conversation to be announced and its registration to return", func() bool {
		c := r.machine.View().Claim
		return c.State == supervise.StateReady && c.PodSessionRegistered == c.Locator.Incarnation
	})
	testwait.Returns(t, "the broker callback to settle", r.machine.Wait)
	r.pass()
	r.wantRegisteredTaskBinding(worker, expectedKey)
}

func TestRegistrationRetryWakesTheTaskThatWaitedForTheWorkerKey(t *testing.T) {
	t.Parallel()
	clock := newWaveClock()
	broker := &expiringBroker{t: t, clock: clock}
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if attempts.Add(1) == 1 {
			http.Error(w, "registration temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		broker.ServeHTTP(w, req)
	}))
	defer server.Close()
	r := newOldPodRigWithRegistrar(t, true, onClaudeCode, testWorkerRegistrar(t, server), clock)
	wakes := make(chan claim.Token, 4)
	runs := r.w.agentRuns
	runs.mu.Lock()
	runs.readIssues = func(token claim.Token) { wakes <- token }
	runs.mu.Unlock()

	worker, expectedKey := r.startConvertedTaskWorker(r.pass)
	testwait.Eventually(t, "the worker to be ready after the failed initial registration", func() bool {
		return r.machine.Published().State == supervise.StateReady && attempts.Load() == 1
	})
	testwait.Returns(t, "the failed registration to settle", r.machine.Wait)
	r.pass()
	before := r.launch()
	if before.Session != "" || len(wakes) != 0 || slices.ContainsFunc(r.board.bindings, func(b report.Binding) bool {
		return b.Session != ""
	}) {
		t.Fatal("the worker's task was bound or woken before the broker confirmed its key")
	}
	if _, err := r.board.TaskLaunchText(t.Context(), before.TaskLaunch, worker, before.TaskLaunchProof); err == nil {
		t.Fatal("the worker could read its task before the broker confirmed its key")
	}

	clock.advance(time.Minute)
	testwait.Returns(t, "the successful broker retry and its callback to settle", r.machine.Wait)
	writes := broker.taken()
	if attempts.Load() != 2 || len(writes) != 1 || writes[0].session != worker || writes[0].thumbprint != expectedKey {
		t.Fatal("the retry did not register the original process key")
	}
	c, found, err := r.st.ReadClaim(t.Context(), r.token)
	if err != nil || !found || c.Locator == nil || c.PodSessionRegistered != c.Locator.Incarnation {
		t.Fatalf("the retry did not persist the registration for the original process: found %t, error %v", found, err)
	}
	select {
	case token := <-wakes:
		if token != r.token {
			t.Fatal("registration woke a different claim")
		}
		r.pass()
	default:
		t.Fatal("the broker retry registered the worker but did not wake its waiting task launch")
	}
	r.wantRegisteredTaskBinding(worker, expectedKey)
	r.wantTask(0, before.Launch)
	after := r.launch()
	if after.TaskLaunch != before.TaskLaunch || after.BindingID != before.BindingID ||
		after.ProcessGeneration != before.ProcessGeneration || after.Session != worker || len(wakes) != 0 {
		t.Fatal("registration retry did not bind and wake the original launch exactly once")
	}
	word, err := r.board.TaskLaunchText(t.Context(), after.TaskLaunch, worker, after.TaskLaunchProof)
	if err != nil || !word.Eligible || word.TaskText == nil || word.TaskText.Text == "" {
		t.Fatalf("the confirmed worker could not read its task: %v", err)
	}
}

func TestLostKeyedConfirmationRetainsTheOriginalProcessForRetirement(t *testing.T) {
	t.Parallel()
	broker := &expiringBroker{t: t, clock: newWaveClock()}
	server := httptest.NewServer(broker)
	defer server.Close()
	r := newOldPodRigWithRegistrar(t, true, onClaudeCode, testWorkerRegistrar(t, server), nil)
	worker, expectedKey := r.startConvertedTaskWorker(func() {
		if err := r.machine.StartTaskProcess(t.Context(), "", false, supervise.EndsWithIssue, nil); err != nil {
			t.Fatal(err)
		}
	})
	testwait.Eventually(t, "the reused worker to have a registered key", func() bool {
		c := r.machine.Published()
		return c.State == supervise.StateReady && r.machine.TaskWorkerKey(c) != ""
	})
	original := r.machine.Claim()
	if r.launch().ProcessLocator != nil {
		t.Fatal("the control launch already has a process attached")
	}

	r.board.loseReply = true
	if err := r.reconcileLaunch(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("the first confirmation did not lose its response: %v", err)
	}
	r.wantRegisteredTaskBinding(worker, expectedKey)
	held := r.launch()
	if held.Session != "" || held.ProcessLocator == nil || held.ProcessLocator.Incarnation != original.Locator.Incarnation ||
		held.ProcessGeneration != original.Generation {
		t.Fatal("Dispatch accepted the key before the daemon had recorded the original process")
	}

	r.dies()
	r.board.confirming = func() {
		if !slices.Contains(r.board.retired, held.Launch) {
			t.Fatal("the successor requested authority before Dispatch got the original process end")
		}
	}
	r.pass()
	if next := r.launch(); r.board.confirming != nil || next.Launch != held.Launch+1 ||
		next.BindingID == held.BindingID || next.Session != "" {
		t.Fatal("recovery did not retire the old launch and reserve its successor without the old key")
	}
}

func TestAWorkerLearnsTheBranchOfEachTaskThatItTakesByItsKey(t *testing.T) {
	t.Parallel()
	for name, loses := range map[string]bool{"Dispatch's answer arrives": false, "Dispatch's answer gets lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(&expiringBroker{t: t, clock: newWaveClock()})
			defer server.Close()
			r := newOldPodRigWithRegistrar(t, true, onClaudeCode, testWorkerRegistrar(t, server), nil)
			worker, expectedKey := r.startConvertedTaskWorker(func() {
				if err := r.machine.StartTaskProcess(t.Context(), "", false, supervise.EndsWithIssue, nil); err != nil {
					t.Fatal(err)
				}
			})
			testwait.Eventually(t, "the worker to have a registered key", func() bool {
				c := r.machine.Published()
				return c.State == supervise.StateReady && r.machine.TaskWorkerKey(c) != ""
			})
			for _, task := range []string{"build", "docs"} {
				if task != r.task {
					r.reserves(task, "b2f9b4b6-9f6c-4a55-8a80-7d2f3f0f9a11")
					if !loses {
						r.handle(supervise.StreamTurnStart{Claim: r.token})
						if state := r.machine.Claim().State; state != supervise.StateWorking {
							t.Fatalf("the worker is %s, want it in an open turn", state)
						}
					}
				}
				r.board.bindings, r.board.loseReply = nil, loses
				if err := r.reconcileLaunch(); loses && !errors.Is(err, io.ErrUnexpectedEOF) || !loses && err != nil {
					t.Fatalf("the first confirmation of %s: %v", task, err)
				}
				if loses {
					r.pass()
				}
				r.wantRegisteredTaskBinding(worker, expectedKey)
				launch := r.launch()
				if launch.Launch != 1 || launch.Session != worker {
					t.Fatalf("%s is launch %d in session %q, want launch 1 in %s", task, launch.Launch, launch.Session, worker)
				}
				saved := r.board.texts[launch.TaskLaunch]
				if saved == nil {
					t.Fatalf("%s has no text", task)
				}
				branch := taskbranch.Of(custodyTestIssue, task, 0)
				if !strings.Contains(saved.Text, "working-copy --branch "+branch) || strings.Contains(saved.Text, "already holds commits") {
					t.Errorf("the text of %s does not send its agent to the working copy of %s alone:\n%s", task, branch, saved.Text)
				}
				recorded, err := r.st.TaskLaunchBranches(t.Context(), custodyTestIssue)
				if err != nil || !slices.ContainsFunc(recorded, func(l taskbranch.Launch) bool {
					return l.TaskKey == task && l.Branch != nil && *l.Branch == branch
				}) {
					t.Errorf("the recorded branches are %+v, %v, want %s for %s", recorded, err, branch, task)
				}
			}
		})
	}
}

func testWorkerRegistrar(t *testing.T, server *httptest.Server) brokerRegistrar {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "registrar")
	if err := os.WriteFile(tokenFile, []byte("the-daemon's-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return brokerRegistrar{client: &cipher.Client{URL: server.URL, TokenFile: tokenFile, HTTP: server.Client()}}
}

func (r *oldPodRig) startConvertedTaskWorker(start func()) (session, key string) {
	r.t.Helper()
	const pod, generation = "worker-key-pod", 1
	r.pods.replacePod(pod, newWay)
	r.rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: r.token, Incarnation: runtime.SandboxIncarnation(pod, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "example", Name: pod, PodUID: pod, Container: runtime.IssuePodContainer, Generation: generation},
	}})
	start()
	r.wantStarts(newWay)
	_, expectedKey, err := cipher.NewPaneKey()
	if err != nil {
		r.t.Fatal(err)
	}
	const worker = "worker-key-conversation"
	r.conn.SetAgentSecretsToken("token-of-" + pod)
	r.w.agentRuns.AgentStateTold(r.token, pod, 1, shimwire.LauncherChild{
		Generation: generation, PID: 42,
		Agent:        &shimwire.LauncherAgent{Session: worker, Conversation: worker},
		AgentSecrets: &shimwire.AgentSecretsHello{Thumbprint: expectedKey},
	})
	return worker, expectedKey
}

func (r *oldPodRig) wantRegisteredTaskBinding(worker, expectedKey string) {
	r.t.Helper()
	for _, b := range r.board.bindings {
		if b.Session == "" {
			continue
		}
		if b.Session != worker || b.WorkerKey == nil || *b.WorkerKey != expectedKey {
			r.t.Fatal("the daemon confirmed a worker session without the key its pod registered")
		}
		return
	}
	r.t.Fatal("the daemon never confirmed the real registered session on the task launch")
}

func TestARoleOutsideACPRolesKeepsTheOldWayInEachPod(t *testing.T) {
	t.Parallel()
	for name, programs := range map[string][]string{"pod that runs the program": {newWay}, "pod that does not": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOldPodRig(t, false)
			r.pods.replacePod("pod-1", programs...)
			r.pass()
			r.wantStarts(oldWay)
			r.readyThenPass()
			r.wantTask(1)
			if logs := r.logs.String(); strings.Contains(logs, oldPodStartLine) {
				t.Errorf("a role that does not move is logged as one that waits for a new pod:\n%s", logs)
			}
		})
	}
}

func TestAnImageWithoutTheProgramCostsNoLaunchAndTheTaskStartsTheOldWay(t *testing.T) {
	t.Parallel()
	r := newOldPodRig(t, true)
	r.pass()
	r.wantStarts()
	r.wantUncharged()
	r.wantNextPassSoon()
	r.pass()
	r.wantStarts(oldWay)
	r.wantUncharged()
	r.readyThenPass()
	r.wantTask(1, 1)
}

func TestATaskArrivesOnceWhereItsPodIsReplacedBetweenItsLaunchAndItsStart(t *testing.T) {
	t.Parallel()
	t.Run("by a pod that runs the program", func(t *testing.T) {
		t.Parallel()
		r := newOldPodRig(t, true)
		r.pods.replacePod("pod-old")
		r.board.confirming = func() { r.pods.replacePod("pod-new", newWay) }
		r.pass()
		r.wantStarts(oldWay)
		r.readyThenPass()
		r.wantTask(1)
	})
	t.Run("by a pod that does not", func(t *testing.T) {
		t.Parallel()
		r := newOldPodRig(t, true)
		r.pods.replacePod("pod-new", newWay)
		r.board.confirming = func() { r.pods.replacePod("pod-old") }
		r.pass()
		r.wantStarts()
		r.wantUncharged()
		r.wantNextPassSoon()
		r.pass()
		r.wantStarts(oldWay)
		r.readyThenPass()
		r.wantTask(1, 1)
	})
}

func TestATaskThatReplacesALivingProgramFollowsTheWayOfItsOwnStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
		living, atLaunch, atStart string
		want                      string
		refused                   bool
	}{
		{name: "an old program in a pod that is new by now", living: oldWay, atLaunch: newWay, atStart: newWay, want: newWay},
		{name: "the launcher's program in a pod that is old by now", living: newWay, atLaunch: oldWay, atStart: oldWay, want: oldWay},
		{name: "a new pod between the launch and the start", living: oldWay, atLaunch: oldWay, atStart: newWay, want: oldWay},
		{name: "an old pod between the launch and the start", living: newWay, atLaunch: newWay, atStart: oldWay, want: oldWay, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOldPodRig(t, true)
			podThatRuns := func(name, program string) {
				if program == oldWay {
					r.pods.replacePod(name)
				} else {
					r.pods.replacePod(name, program)
				}
			}
			podThatRuns("pod-1", tc.living)
			if err := r.machine.StartTaskProcess(t.Context(), "", false, supervise.EndsWithIssue, nil); err != nil {
				t.Fatal(err)
			}
			r.sayReady(r.token, r.machine)
			r.wantStarts(tc.living)

			r.model = anotherModel
			podThatRuns("pod-2", tc.atLaunch)
			r.board.confirming = func() { podThatRuns("pod-3", tc.atStart) }
			r.pass()
			if tc.refused {
				r.wantStarts(tc.living)
				r.wantNextPassSoon()
				r.pass()
			}
			r.wantStarts(tc.living, tc.want)
			r.wantUncharged()
			r.readyThenPass()
			switch {
			case tc.want == newWay:
				r.wantTask(0, 1)
			case tc.refused:
				r.wantTask(1, 1)
			default:
				r.wantTask(1)
			}
		})
	}
}

func TestAMoveDropsWhatTheOldWayStillHeldForTheAgent(t *testing.T) {
	t.Parallel()
	t.Run("the task's delivery", func(t *testing.T) {
		t.Parallel()
		r := newOldPodRig(t, true)
		r.pods.replacePod("pod-old")
		r.pass()
		r.holdSend.Store(true)
		r.readyThenPass()
		if p := r.machine.Claim().Pending; p == nil || p.TaskLaunch == nil {
			t.Fatalf("the process of the old way holds %+v, want its task's delivery", p)
		}
		r.wantTask(0)
		r.pods.replacePod("pod-new", newWay)
		r.dies()
		r.holdSend.Store(false)
		r.pass()
		r.wantStarts(oldWay, newWay)
		r.readyThenPass()
		r.wantTask(0, r.launch().Launch)
	})
	t.Run("the notice of an ended turn", func(t *testing.T) {
		t.Parallel()
		r := newOldPodRig(t, true)
		r.pods.replacePod("pod-old")
		r.pass()
		r.readyThenPass()
		r.takesTheTask()
		r.dies()
		r.pass()
		r.wantStarts(oldWay, oldWay)
		r.holdSend.Store(true)
		r.sayReady(r.token, r.machine)
		if p := r.machine.Claim().Pending; p == nil || !p.Relaunch() {
			t.Fatalf("the second process of the old way holds %+v, want the notice of the turn that ended", p)
		}
		r.pods.replacePod("pod-new", newWay)
		r.dies()
		r.holdSend.Store(false)
		r.pass()
		r.wantStarts(oldWay, oldWay, newWay)
		r.readyThenPass()
		r.wantTask(1, r.launch().Launch)
	})
}

func TestARoleThatComesBackToAnOldPodIsToldOfItsEndedTurn(t *testing.T) {
	t.Parallel()
	r := newOldPodRig(t, true)
	r.pods.replacePod("pod-new", newWay)
	r.pass()
	r.readyThenPass()
	r.wantTask(0, 1)
	r.handle(supervise.StreamTurnStart{Claim: r.token})
	r.pods.replacePod("pod-old")
	r.dies()
	r.pass()
	r.wantStarts(newWay, oldWay)
	r.readyThenPass()
	r.wantTask(1, 1)
	if got := r.conn.Prompts()[0].Message; !strings.Contains(got, "The turn you were in was interrupted.") {
		t.Fatalf("the agent was told %q, want the turn that its relaunch ended", got)
	}
}

func TestAnOldPodIsLoggedOnceForEachClaim(t *testing.T) {
	t.Parallel()
	r := newOldPodRig(t, true)
	start := func() {
		t.Helper()
		if _, err := r.sup.deps.Specs.SpawnSpec(t.Context(), r.machine.Claim()); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		pod   string
		lines int
	}{{"pod-old", 1}, {"pod-old", 1}, {"pod-older", 2}} {
		r.pods.replacePod(step.pod)
		start()
		if got := strings.Count(r.logs.String(), oldPodStartLine); got != step.lines {
			t.Fatalf("a start in %s left %d lines, want %d:\n%s", step.pod, got, step.lines, r.logs.String())
		}
	}
	for _, want := range []string{"pod=pod-old", "program=" + newWay, fmt.Sprintf("claim=%s", r.token)} {
		if !strings.Contains(r.logs.String(), want) {
			t.Errorf("the line names no %s:\n%s", want, r.logs.String())
		}
	}
}

func TestAMessageForARoleFollowsTheWayOfItsNextStart(t *testing.T) {
	t.Parallel()
	r := newOldPodRig(t, true)
	for _, tc := range []struct {
		pod      string
		programs []string
		command  bool
	}{{"", nil, true}, {"pod-old", nil, false}, {"pod-new", []string{newWay}, true}} {
		r.pods.replacePod(tc.pod, tc.programs...)
		next := supervise.Claim{Token: r.token, Role: claim.RoleImplementer}
		if machine, queued := r.machine.TakesTasksByCommand(), r.w.outbox.claimByCommand(next); machine != tc.command || queued != tc.command {
			t.Errorf("in the pod %q the machine takes tasks by command %t and the outbox reads %t, want %t", tc.pod, machine, queued, tc.command)
		}
	}
}

func TestTheDaemonAsksItsRuntimeForTheProgramsOfAPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		backend runtime.Backend
		program string
		old     []string
	}{
		{runtime.BackendClaude, shimwire.AgentProgramClaudeCode, nil},
		{runtime.BackendOmp, shimwire.AgentProgramOhMyPi, []string{shimwire.AgentProgramClaudeCode}},
	} {
		t.Run(string(tc.backend), func(t *testing.T) {
			t.Parallel()
			st, err := store.Open(t.Context(), isolatedOutboxPool(t).Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			cfg := config.Config{Project: "T" + randomSuffix(t)[:9], StateDir: shortTempDir(t), Runtime: config.Runtime{Name: "tmux"},
				WorkerRPCTimeout: 5 * time.Second, ACPRoles: []claim.Role{claim.RoleImplementer},
				WorkerBackends: map[claim.Role]runtime.Backend{claim.RoleImplementer: tc.backend}}
			project, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			pods := &launcherPods{Runtime: fake.NewRuntime(), registry: taskway.NewRegistry()}
			pods.replacePod("pod-old", tc.old...)
			s, err := openSupervision(t.Context(), cfg, quietLogger(), plan{
				project: project, stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket),
				newRuntime: fakeRuntime(pods, &built{}).runtime, clock: stillClock{}, release: &projectRelease{},
				agentProgramOf: agentPrograms(cfg.ACPRole, cfg.BackendFor),
			}, st, nil, nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.stop)
			launches, ok := s.supervisor.deps.Specs.(specs)
			if !ok {
				t.Fatalf("the daemon's launch specs are %T", s.supervisor.deps.Specs)
			}
			next := supervise.Claim{Token: mustClaimToken(t, custodyTestIssue, claim.RoleImplementer), Role: claim.RoleImplementer}
			if way := launches.wayOfStart(t.Context(), next); way.oldPod != "pod-old" || way.program != "" {
				t.Errorf("the next start goes the way %+v, want the old way in pod-old", way)
			}
			if launches.oldPods == nil {
				t.Error("the daemon keeps no record of the old pods that it logged")
			}
			if s.supervisor.deps.TaskByCommand(next) {
				t.Error("the supervisor gives a role in an old pod its task by command")
			}
			pods.replacePod("pod-new", tc.program)
			if way := launches.wayOfStart(t.Context(), next); way.program != tc.program || !s.supervisor.deps.TaskByCommand(next) {
				t.Errorf("the next start in the new pod goes the way %+v, want its program and its task by command", way)
			}
		})
	}
}
