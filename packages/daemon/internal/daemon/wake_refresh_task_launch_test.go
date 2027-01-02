package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	olderPluginAgent, olderPluginTask          = "same-worker", "build"
	olderPluginSession, olderPluginSessionFile = "ses-older-plugin", "/sessions/older.jsonl"
)

type olderPluginWorker struct {
	t        *testing.T
	st       *store.Store
	r        *issueRig
	m        *supervise.Machine
	worker   claim.Token
	held     supervise.Claim
	older    int
	oldConn  *fake.Conn
	client   *olderPluginConfirmations
	place    report.Placement
	teamRun  string
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	w        *workflowRuntime
}

func newOlderPluginWorker(t *testing.T) *olderPluginWorker {
	t.Helper()
	const model, repo = "old-provider/old-model", "acme/widgets"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	older := api.DaemonAPIVersion() - 1

	before := newIssueRig(t)
	before.sup.store, before.sup.deps.Store = st, st
	before.sup.deps.TaskClaim, before.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	before.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
	_, err := st.OpenTreeLifecycle(ctx, before.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(before.project, custodyTestIssue, olderPluginAgent)
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := createPinnedForTest(t, before.sup, ctx, supervise.Claim{Token: worker, Project: before.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	before.conns.Register(worker, fake.NewConn())
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	previousTask := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: olderPluginAgent, Model: model, Repository: repo}
	if err := first.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: previousTask, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	started := first.Claim()
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: worker, Generation: started.Generation, Session: olderPluginSession, SessionFile: olderPluginSessionFile, PluginContract: older},
		supervise.RequestReady{Claim: worker, Generation: started.Generation, Session: olderPluginSession},
	} {
		if err := first.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for the older plugin's worker: %v", ev, err)
		}
	}
	testwait.Returns(t, "the earlier daemon's machine to settle", first.Wait)
	held := first.Claim()
	if held.State != supervise.StateReady || held.PluginContract != older || held.Locator == nil || held.Pending != nil {
		t.Fatalf("the older plugin's worker is %+v, want it ready on contract %d with no task", held, older)
	}
	previous := recordReadyTaskLaunch(t, st, held, previousTask, &place)

	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
	r.sup.deps.PluginRelaunchable = true
	r.sup.deps.RefreshGate = supervise.NewRefreshGate(0)
	oldConn := fake.NewConn()
	r.conns.Register(worker, oldConn)
	stored, err := st.LiveClaims(ctx, r.project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.sup.restore(ctx, stored); err != nil {
		t.Fatal(err)
	}
	m, ok := r.sup.Machine(worker)
	if !ok {
		t.Fatal("the released daemon supervises no worker")
	}

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, olderPluginTask, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	definition := dispatch.WorkflowTask{ID: olderPluginTask, Role: "implementer", Type: "implementation", Agent: olderPluginAgent, Model: model, Repository: repo}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: olderPluginTask, TeamRun: take.TeamRun, Definition: definition, Current: true}
	p := &olderPluginWorker{t: t, st: st, r: r, m: m, worker: worker, held: held, older: older, oldConn: oldConn, place: place, teamRun: take.TeamRun,
		snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt, previous}},
		slot:     dispatch.WorkflowTaskSlot{ID: olderPluginTask, Key: olderPluginTask, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}}
	p.client = &olderPluginConfirmations{placement: place, starts: p.starts, stops: func() int { return len(r.rt.CallsOf("Stop")) }}
	p.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: p.client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	return p
}

func (p *olderPluginWorker) starts() int {
	return len(p.r.rt.CallsOf("Spawn")) + len(p.r.rt.CallsOf("Resume"))
}

func (p *olderPluginWorker) reconcile(stage string) {
	p.t.Helper()
	if err := p.w.launchSelectedTask(p.t.Context(), p.snapshot, p.slot); err != nil {
		p.t.Fatalf("%s: %v", stage, err)
	}
	claimSettled(p.t, p.r.sup, p.worker)
}

func (p *olderPluginWorker) launch() store.SavedTaskLaunch {
	p.t.Helper()
	launch, found, err := p.st.LatestTaskLaunch(p.t.Context(), custodyTestIssue, olderPluginTask, custodyTestAttempt)
	if err != nil || !found {
		p.t.Fatalf("the task's launch: found %t, error %v", found, err)
	}
	return launch
}

func (p *olderPluginWorker) sweep() {
	p.t.Helper()
	s := &supervision{log: quietLogger(), supervisor: p.r.sup, claims: []supervise.Claim{p.m.Claim()}, plan: plan{pluginRelaunchable: true},
		refreshGate: supervise.NewRefreshGate(0)}
	s.refreshStalePlugins(p.t.Context(), s.claims, "sweep")
	claimSettled(p.t, p.r.sup, p.worker)
}

func (p *olderPluginWorker) register(generation uint64, contract int) error {
	return p.m.Handle(p.t.Context(), supervise.RequestRegister{Claim: p.worker, Generation: generation, Session: olderPluginSession,
		SessionFile: olderPluginSessionFile, PluginContract: contract})
}

// A worker on an older plugin finishes its task and idles across a release. The daemon refuses every call of
// that process, so its next task in the selected plan is not given to it. The task's start confirms its
// first launch in Dispatch, ends the old process once and starts the same session again in a process on the
// current plugin, with no wait for the stale-plugin lane. The first prompt of that process, once it registers
// on the current plugin, is the first launch's record with the task, under that launch's binding.
func TestAnOlderPluginsWorkerMovesOnceForItsNextTaskLaunch(t *testing.T) {
	t.Parallel()
	p := newOlderPluginWorker(t)
	r, m, held := p.r, p.m, p.held

	p.reconcile("give the older plugin's worker its next task")
	given := p.launch()
	if given.Launch != 1 || given.ProcessGeneration != held.Generation+1 {
		t.Fatalf("the next task's launch is %+v, want launch 1 bound to the process after generation %d", given, held.Generation)
	}
	stops, resumes := r.rt.CallsOf("Stop"), r.rt.CallsOf("Resume")
	if len(stops) != 1 || stops[0].Locator.Incarnation != held.Locator.Incarnation || p.starts() != 1 || len(resumes) != 1 ||
		resumes[0].Spec.Generation != given.ProcessGeneration || resumes[0].Spec.ResumeSessionID != olderPluginSession {
		t.Fatalf("the start stopped %+v and the runtime saw %v, want the older plugin's process %s ended once and session %q resumed once at generation %d",
			stops, r.rt.Methods(), held.Locator.Incarnation, olderPluginSession, given.ProcessGeneration)
	}
	if seen := p.client.seen(); len(seen) == 0 || seen[0].stopsBefore != 0 {
		t.Fatalf("Dispatch confirmed %+v, want the first confirmation before the older plugin's process was stopped", seen)
	}
	confirmed := 0
	for _, c := range p.client.seen() {
		if c.number != 1 || c.binding.BindingID != given.BindingID || c.startsBefore != 0 {
			t.Fatalf("Dispatch confirmed %+v after %d starts, want launch 1 under binding %s confirmed before any process started",
				c, c.startsBefore, given.BindingID)
		}
		confirmed++
	}
	if confirmed == 0 || len(p.client.retirements()) != 0 || len(p.oldConn.Prompts()) != 0 {
		t.Fatalf("Dispatch confirmed launch 1 %d times and retired %v, and the old process got %d prompts; want a confirmation, no retirement and no prompt",
			confirmed, p.client.retirements(), len(p.oldConn.Prompts()))
	}

	p.sweep()
	if len(r.rt.CallsOf("Stop")) != 1 || p.starts() != 1 {
		t.Fatalf("the stale-plugin lane after the start left the runtime with %v, want nothing more stopped or started", r.rt.Methods())
	}

	current := fake.NewConn()
	r.conns.Register(p.worker, current)
	if err := p.register(given.ProcessGeneration, api.DaemonAPIVersion()); err != nil {
		t.Fatalf("register the replacement: %v", err)
	}
	if err := m.Handle(t.Context(), supervise.RequestReady{Claim: p.worker, Generation: given.ProcessGeneration, Session: olderPluginSession}); err != nil {
		t.Fatalf("ready the replacement: %v", err)
	}
	p.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: given.Launch, Agent: olderPluginAgent, Placement: &p.place}}
	p.reconcile("give the replacement its launch")
	bound := p.launch()
	prompts := current.Prompts()
	if bound.Launch != 1 || bound.Session != olderPluginSession || bound.ProcessGeneration != m.Claim().Generation ||
		len(prompts) != 1 || prompts[0].DeliveryID != bound.BindingID {
		t.Fatalf("the replacement holds launch %+v and was sent %d prompts (%+v), want one prompt under launch 1's binding to its registered session %q",
			bound, len(prompts), prompts, olderPluginSession)
	}
	text := prompts[0].Message
	if !strings.Contains(text, "Work on task "+olderPluginTask+" of "+custodyTestIssue) || strings.Count(text, `"launch":`) != 1 ||
		!strings.Contains(text, `"launch":1,"binding_id":"`+bound.BindingID+`"`) {
		t.Fatalf("the replacement's first prompt is %q, want the task with launch 1's record, and no other launch's", text)
	}
	if len(p.oldConn.Prompts()) != 0 || p.starts() != 1 || m.Claim().PluginContract != api.DaemonAPIVersion() {
		t.Fatalf("after the move the old process got %d prompts, %d processes started and the claim is on contract %d; want none, one and %d",
			len(p.oldConn.Prompts()), p.starts(), m.Claim().PluginContract, api.DaemonAPIVersion())
	}
}

// TestAnOlderPluginsRestartThatRegistersTheOlderContractAgainIsCharged: the task's start that moves a worker onto the
// current plugin records that relaunch, as the stale-plugin lane does. So a new process that registers the older contract
// again is refused and charged one launch failure, and is not relaunched once more for free.
func TestAnOlderPluginsRestartThatRegistersTheOlderContractAgainIsCharged(t *testing.T) {
	t.Parallel()
	p := newOlderPluginWorker(t)

	p.reconcile("give the older plugin's worker its next task")
	given := p.launch()
	if c := p.m.Claim(); given.ProcessGeneration != p.held.Generation+1 || c.PluginRelaunchFor != api.DaemonAPIVersion() {
		t.Fatalf("the start bound launch %+v and marked the claim for contract %d, want the process after generation %d and the mark %d",
			given, c.PluginRelaunchFor, p.held.Generation, api.DaemonAPIVersion())
	}
	p.r.conns.Register(p.worker, fake.NewConn())
	err := p.register(given.ProcessGeneration, p.older)
	claimSettled(t, p.r.sup, p.worker)
	if refusal := claim.StalePluginContract(p.older, api.DaemonAPIVersion()); !errors.Is(err, refusal) {
		t.Fatalf("the restarted process's registration on contract %d answered %v, want %v", p.older, err, refusal)
	}
	if c := p.m.Claim(); c.Budgets.LaunchFailures != 1 {
		t.Fatalf("the restarted process that registered contract %d again cost %d launch failures, want 1", p.older, c.Budgets.LaunchFailures)
	}
}

// TestTheStalePluginLaneEndsAnOlderProcessThatHoldsItsTaskLaunch: a launch that was bound to the older plugin's process
// before the release stays with that process, which the daemon sends nothing. The stale-plugin lane ends that process
// once, and the next launch, confirmed in Dispatch before its process starts, goes on in the recorded session.
func TestTheStalePluginLaneEndsAnOlderProcessThatHoldsItsTaskLaunch(t *testing.T) {
	t.Parallel()
	p := newOlderPluginWorker(t)
	ctx, r, held := t.Context(), p.r, p.held
	identity := claim.TaskLaunch{Issue: custodyTestIssue, Task: olderPluginTask, Attempt: custodyTestAttempt, Launch: 1}
	bound, err := p.st.ReserveRunningTaskLaunch(ctx, identity, p.teamRun, p.worker, held.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.st.RecordTaskSession(ctx, bound, olderPluginSession); err != nil {
		t.Fatal(err)
	}

	p.reconcile("give the older plugin's process the launch it holds")
	given := p.launch()
	if given.Launch != 1 || given.Session != olderPluginSession || given.ProcessGeneration != held.Generation {
		t.Fatalf("the task's launch is %+v, want launch 1 bound to %q at generation %d", given, olderPluginSession, held.Generation)
	}
	if pending := p.m.Claim().Pending; pending == nil || pending.ID != given.BindingID || !pending.ConfirmedAt.IsZero() ||
		len(p.oldConn.Prompts()) != 0 || p.starts() != 0 || len(r.rt.CallsOf("Stop")) != 0 {
		t.Fatalf("the older plugin's worker holds %+v after %d prompts and the runtime saw %v, want launch 1 owed, sent to no process, and the process kept",
			pending, len(p.oldConn.Prompts()), r.rt.Methods())
	}

	p.sweep()
	if stops := r.rt.CallsOf("Stop"); len(stops) != 1 || stops[0].Locator.Incarnation != held.Locator.Incarnation || p.starts() != 0 {
		t.Fatalf("the lane stopped %+v and started %d processes, want the older plugin's process %s ended once and nothing started",
			stops, p.starts(), held.Locator.Incarnation)
	}

	p.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: given.Launch, Session: olderPluginSession, Agent: olderPluginAgent, Placement: &p.place}}
	p.reconcile("start the next launch")
	next := p.launch()
	confirmed := 0
	for _, c := range p.client.seen() {
		if c.number == next.Launch && c.binding.BindingID == next.BindingID && c.startsBefore == 0 {
			confirmed++
		}
	}
	resumes := r.rt.CallsOf("Resume")
	if next.Launch != 2 || confirmed == 0 || !slices.Equal(p.client.retirements(), []uint64{1}) || p.starts() != 1 || len(resumes) != 1 ||
		resumes[0].Spec.Generation != next.ProcessGeneration || resumes[0].Spec.ResumeSessionID != olderPluginSession {
		t.Fatalf("after the lane the task's launch is %+v, confirmed %d times before a start, Dispatch retired %v and the runtime saw %v; want launch 2 confirmed, launch 1 retired and session %q resumed once",
			next, confirmed, p.client.retirements(), r.rt.Methods(), olderPluginSession)
	}
}

type olderPluginConfirmation struct {
	number       uint64
	binding      report.Binding
	startsBefore int
	stopsBefore  int
}

type olderPluginConfirmations struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	placement report.Placement
	starts    func() int
	stops     func() int
	mu        sync.Mutex
	made      []olderPluginConfirmation
	retired   []uint64
}

func (c *olderPluginConfirmations) ConfirmTaskLaunch(_ context.Context, _, _ string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.made = append(c.made, olderPluginConfirmation{number: number, binding: binding, startsBefore: c.starts(), stopsBefore: c.stops()})
	return report.Confirmation{Placement: &c.placement}, nil
}

func (c *olderPluginConfirmations) RetireReportLaunch(_ context.Context, _, _ string, number uint64) (report.Retirement, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retired = append(c.retired, number)
	return report.Retirement{}, nil
}

func (c *olderPluginConfirmations) seen() []olderPluginConfirmation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.made)
}

func (c *olderPluginConfirmations) retirements() []uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.retired)
}
