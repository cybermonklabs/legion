package daemon

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// A worker on an older plugin finishes its task and idles across a release. Its next task in the
// selected plan reaches it through Dispatch's confirmation of a launch, and the old process is sent
// none of it. The stale-plugin lane then ends that process once, for that task. The next launch is
// confirmed in Dispatch before its process starts, and the first prompt of that process, once it
// registers on the current plugin, is the one launch's record with the task, under that launch's
// binding.
func TestAnOlderPluginsWorkerMovesOnceForItsNextTaskLaunch(t *testing.T) {
	t.Parallel()
	const model, repo, agent, task = "old-provider/old-model", "acme/widgets", "same-worker", "build"
	const session, sessionFile = "ses-older-plugin", "/sessions/older.jsonl"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	older := api.DaemonAPIVersion() - 1

	before := newIssueRig(t)
	before.sup.store, before.sup.deps.Store = st, st
	before.sup.deps.TaskClaim, before.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	before.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model}}}
	life, err := st.OpenTreeLifecycle(ctx, before.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(before.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := createPinnedForTest(t, before.sup, ctx, supervise.Claim{Token: worker, Project: before.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	before.conns.Register(worker, fake.NewConn())
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	previousTask := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
	if err := first.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: previousTask, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	started := first.Claim()
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: worker, Generation: started.Generation, Session: session, SessionFile: sessionFile, PluginContract: older},
		supervise.RequestReady{Claim: worker, Generation: started.Generation, Session: session},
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
	starts := func() int { return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) }

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Definition: definition, Current: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{attempt, previous}}
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	client := &olderPluginConfirmations{placement: place, starts: starts}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	reconcile := func(stage string) {
		t.Helper()
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
		claimSettled(t, r.sup, worker)
	}

	reconcile("give the older plugin's worker its next task")
	given, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || given.Launch != 1 || given.Session != session || given.ProcessGeneration != held.Generation {
		t.Fatalf("the next task's launch is %+v (found %t, error %v), want launch 1 bound to %q at generation %d", given, found, err, session, held.Generation)
	}
	if p := m.Claim().Pending; p == nil || p.ID != given.BindingID || !p.ConfirmedAt.IsZero() || len(oldConn.Prompts()) != 0 || starts() != 0 {
		t.Fatalf("the older plugin's worker holds %+v after %d prompts and %d starts, want launch 1 owed and sent to no process",
			p, len(oldConn.Prompts()), starts())
	}

	s := &supervision{log: quietLogger(), supervisor: r.sup, claims: []supervise.Claim{m.Claim()}, plan: plan{pluginRelaunchable: true},
		refreshGate: supervise.NewRefreshGate(0)}
	s.refreshStalePlugins(ctx, s.claims, "sweep")
	claimSettled(t, r.sup, worker)
	if stops := r.rt.CallsOf("Stop"); len(stops) != 1 || stops[0].Locator.Incarnation != held.Locator.Incarnation || starts() != 0 {
		t.Fatalf("the lane stopped %+v and started %d processes, want the older plugin's process %s ended once and nothing started before Dispatch confirms a launch",
			stops, starts(), held.Locator.Incarnation)
	}

	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: given.Launch, Session: session, Agent: agent, Placement: &place}}
	reconcile("start the next launch")
	next, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || next.Launch != 2 || next.ProcessGeneration == 0 {
		t.Fatalf("after the old process ended the task's launch is %+v (found %t, error %v), want launch 2 bound to a process", next, found, err)
	}
	if retired := client.retirements(); !slices.Equal(retired, []uint64{1}) {
		t.Fatalf("Dispatch retired launches %v, want launch 1 only", retired)
	}
	confirmed := 0
	for _, c := range client.seen() {
		if c.number != 2 {
			continue
		}
		confirmed++
		if c.binding.BindingID != next.BindingID || c.startsBefore != 0 {
			t.Fatalf("Dispatch confirmed launch 2 as %+v after %d starts, want binding %s confirmed before any process started",
				c.binding, c.startsBefore, next.BindingID)
		}
	}
	resumes := r.rt.CallsOf("Resume")
	if confirmed == 0 || starts() != 1 || len(resumes) != 1 || resumes[0].Spec.Generation != next.ProcessGeneration ||
		resumes[0].Spec.ResumeSessionID != session || len(r.rt.CallsOf("Stop")) != 1 {
		t.Fatalf("launch 2 was confirmed %d times and the runtime saw %v, want one start of the recorded session at generation %d after Dispatch confirmed it",
			confirmed, r.rt.Methods(), next.ProcessGeneration)
	}

	current := fake.NewConn()
	r.conns.Register(worker, current)
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: worker, Generation: next.ProcessGeneration, Session: session, SessionFile: sessionFile, PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: worker, Generation: next.ProcessGeneration, Session: session},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for the replacement: %v", ev, err)
		}
	}
	snapshot.Attempts[0].Launches = append(snapshot.Attempts[0].Launches, dispatch.WorkflowLaunch{Number: next.Launch, Agent: agent, Placement: &place})
	reconcile("give the replacement its launch")
	bound, _, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	prompts := current.Prompts()
	if err != nil || bound.Launch != 2 || bound.Session != session || bound.ProcessGeneration != m.Claim().Generation ||
		len(prompts) != 1 || prompts[0].DeliveryID != bound.BindingID {
		t.Fatalf("the replacement holds launch %+v and was sent %d prompts (%+v), want one prompt under launch 2's binding to its registered session %q",
			bound, len(prompts), prompts, session)
	}
	text := prompts[0].Message
	if !strings.Contains(text, "Work on task "+task+" of "+custodyTestIssue) || strings.Count(text, `"launch":`) != 1 ||
		!strings.Contains(text, `"launch":2,"binding_id":"`+bound.BindingID+`"`) {
		t.Fatalf("the replacement's first prompt is %q, want the task with launch 2's record, and no other launch's", text)
	}
	if len(oldConn.Prompts()) != 0 || starts() != 1 || m.Claim().PluginContract != api.DaemonAPIVersion() {
		t.Fatalf("after the move the old process got %d prompts, %d processes started and the claim is on contract %d; want none, one and %d",
			len(oldConn.Prompts()), starts(), m.Claim().PluginContract, api.DaemonAPIVersion())
	}
}

type olderPluginConfirmation struct {
	number       uint64
	binding      report.Binding
	startsBefore int
}

type olderPluginConfirmations struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	placement report.Placement
	starts    func() int
	mu        sync.Mutex
	made      []olderPluginConfirmation
	retired   []uint64
}

func (c *olderPluginConfirmations) ConfirmTaskLaunch(_ context.Context, _, _ string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.made = append(c.made, olderPluginConfirmation{number: number, binding: binding, startsBefore: c.starts()})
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
