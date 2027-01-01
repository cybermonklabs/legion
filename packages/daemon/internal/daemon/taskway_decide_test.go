package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type plainDispatch struct{ dispatch.Client }

func decideRig(t *testing.T) (plan, *supervisor, *workflowRuntime, *store.Store, claim.Token) {
	t.Helper()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: rig.project,
		dispatch: &taskConfirmationTestClient{}, releaseMark: &projectRelease{}}
	token, err := claim.AgentToken(rig.project, custodyTestIssue, "agent-one")
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, st, time.Now, quietLogger())
	return plan{agentRuns: runs}, rig.sup, w, st, token
}

func (t *taskwayRuns) decides() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.launches != nil
}

func TestDecideAgentRunsGivesTheRunsWhatTheyDecideWith(t *testing.T) {
	t.Parallel()
	p, sup, w, st, _ := decideRig(t)
	if p.agentRuns.decides() {
		t.Fatal("control: the runs hold their launches before the boot gives them")
	}
	if err := decideAgentRuns(t.Context(), p, sup, w, st); err != nil {
		t.Fatalf("wire the agent runs at the boot: %v", err)
	}
	if !p.agentRuns.decides() {
		t.Fatal("after the boot the runs cannot read the launches of their agents")
	}
}

func TestADeploymentWithoutAgentRunsWiresNothing(t *testing.T) {
	t.Parallel()
	_, sup, w, st, _ := decideRig(t)
	if err := decideAgentRuns(t.Context(), plan{}, sup, w, st); err != nil {
		t.Fatalf("a deployment that runs no agent program = %v, want it to pass", err)
	}
}

func TestADaemonThatRunsAgentProgramsRefusesToStartWithoutItsDecisions(t *testing.T) {
	t.Parallel()
	p, sup, w, st, _ := decideRig(t)
	for _, tc := range []struct {
		name string
		sup  *supervisor
		w    *workflowRuntime
		st   *store.Store
	}{
		{name: "without its supervision", w: w, st: st},
		{name: "without its workflow", sup: sup, st: st},
		{name: "without its store", sup: sup, w: w},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := decideAgentRuns(t.Context(), p, tc.sup, tc.w, tc.st); err == nil {
				t.Fatal("the boot went on, want it to refuse: the launcher would hold a run that the daemon cannot decide")
			}
		})
	}
	plain := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: plainDispatch{}}
	if err := decideAgentRuns(t.Context(), p, sup, plain, st); err == nil || !strings.Contains(err.Error(), "current one") {
		t.Fatalf("a Dispatch client that cannot read a launch = %v, want a refusal that names it", err)
	}
}

// TestABootedDaemonDecidesItsAgentRuns is the one test that fails when nobody calls decideAgentRuns in the
// daemon's boot: it reads the runs of a daemon that booted for real.
func TestABootedDaemonDecidesItsAgentRuns(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	o := fakeRuntime(agentProgramRuntime{Runtime: fake.NewRuntime()}, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	booted := make(chan *taskwayRuns, 1)
	o.bootAgentRuns = func(runs *taskwayRuns) { booted <- runs }
	startDaemon(t, cfg, o)
	var runs *taskwayRuns
	select {
	case runs = <-booted:
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon booted and never named its agent runs")
	}
	if runs == nil {
		t.Fatal("the booted daemon holds no agent runs, and acp_roles names the implementer")
	}
	if !runs.decides() {
		t.Fatal("nobody gave the runs of the booted daemon what they decide with")
	}
}

func TestABootedDaemonHearsOfARegistration(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) { cfg.ACPRoles = []claim.Role{claim.RoleImplementer} })
	r.o.runtime = fakeRuntime(agentProgramRuntime{Runtime: r.rt}, r.built).runtime
	heard := make(chan claim.Token, 10)
	r.o.bootAgentRuns = func(runs *taskwayRuns) { runs.registers(func(token claim.Token) { heard <- token }) }
	r.boot()
	r.controllerUp()
	if token := testwait.Receive(t, "the registration of the controller's session", heard); token != r.controller() {
		t.Fatalf("the daemon heard of a registration of %s, want %s", token, r.controller())
	}
}

func TestARunOrderedWithAnAgentProgramTakesNoDelivery(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 8, PodUID: "pod-8"})
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true },
		&endRecorder{}, time.Now, quietLogger())
	other, err := claim.NewToken("s1", "S1-3", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		runtime    *workflowRuntime
		token      claim.Token
		generation uint64
		want       bool
	}{
		{"the run the daemon ordered this way", &workflowRuntime{agentRuns: runs}, token, 8, true},
		{"another generation of the same claim", &workflowRuntime{agentRuns: runs}, token, 9, false},
		{"a claim that runs the old way", &workflowRuntime{agentRuns: runs}, other, 8, false},
		{"a deployment without the setting", &workflowRuntime{}, token, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.runtime.agentRunOrdered(tc.token, tc.generation); got != tc.want {
				t.Fatalf("agentRunOrdered(%s, %d) = %t, want %t", tc.token, tc.generation, got, tc.want)
			}
		})
	}
}

type readTextDispatch struct {
	taskConfirmationTestClient
	authority startTaskAuthority
}

func (d *readTextDispatch) TaskLaunchText(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	return d.authority.TaskLaunchText(ctx, launch, session, proof)
}

func TestTheBootWiresTheNoticesOfAWaitingTask(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	life, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, _ := readyExecutionWorker(t, rig, life.Epoch, "waits")
	c := machine.View().Claim
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1},
		take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(st.BindTaskProcess(ctx, launch, c.Generation), st.RecordTaskSession(ctx, launch, c.Session)); err != nil {
		t.Fatal(err)
	}
	rows, err := st.TaskProcessLaunches(ctx, worker, c.Generation)
	if err != nil || len(rows) != 1 {
		t.Fatalf("the store holds the launches %+v, error %v, want one", rows, err)
	}
	registry := taskway.NewRegistry()
	registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, rig.sup.post, st, time.Now, quietLogger())
	runs.AgentStateTold(worker, "pod-1", 1, shimwire.LauncherChild{Generation: c.Generation, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: c.Session, Conversation: c.Session}})
	sent := make(chan notify.Message, 10)
	var tries atomic.Int32
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: rig.project, releaseMark: &projectRelease{},
		log: quietLogger(), dispatch: &readTextDispatch{authority: startTaskAuthority{eligible: true, current: rows}},
		outbox: &outbox{supervisor: rig.sup, reportSender: func(_ context.Context, msg notify.Message) error {
			if tries.Add(1) == 1 {
				runs.sessionRegistered(worker)
				return errors.New("no live session")
			}
			sent <- msg
			return nil
		}}}
	if err := decideAgentRuns(ctx, plan{agentRuns: runs}, rig.sup, w, st); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-sent:
		if msg.Target != c.Session {
			t.Fatalf("the message went to %s, want %s", msg.Target, c.Session)
		}
	case <-time.After(taskNoticeRetry - taskNoticePace):
		t.Fatalf("a task waits for its agent, and no message went out soon after its session registered: %d tries", tries.Load())
	}
}

func TestTheBootReadsTheIssueAgainWhenATurnCanHaveEndedAWait(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	_, _, w, st, _ := decideRig(t)
	rig := newIssueRig(t)
	sup := rig.sup
	rig.sup.store, rig.sup.deps.Store = st, st
	life, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, _ := readyExecutionWorker(t, rig, life.Epoch, "waits")
	c := machine.View().Claim
	registry, runs := taskway.NewRegistry(), newTaskwayRuns()
	registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
	runs.serve(taskway.NewAgents(), registry, sup.post, st, time.Now, quietLogger())
	reads := make(chan string, 10)
	w.log, w.life, w.records = quietLogger(), ctx, record.NewStore()
	w.outbox = &outbox{supervisor: sup, reportSender: func(context.Context, notify.Message) error { return nil }}
	w.taskIssues, err = newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}},
		func(_ context.Context, snapshot dispatch.WorkflowSnapshot) error {
			reads <- snapshot.Issue
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := decideAgentRuns(ctx, plan{agentRuns: runs}, sup, w, st); err != nil {
		t.Fatal(err)
	}
	if w.outbox.agentRuns != runs {
		t.Error("the sender of a wait's message cannot see the turns of the agents")
	}
	told := func(connection uint64, agent shimwire.LauncherAgent) {
		agent.Session, agent.Conversation = c.Session, c.Session
		runs.AgentStateTold(worker, "pod-1", connection, shimwire.LauncherChild{Generation: c.Generation, PID: 42, Agent: &agent})
	}
	told(1, shimwire.LauncherAgent{Turn: "turn-1"})
	if read := testwait.Receive(t, "the issue is read when a turn starts", reads); read != custodyTestIssue {
		t.Errorf("the issue %s is read, want %s", read, custodyTestIssue)
	}
	if turn := runs.turnOf(worker, c.Session); turn != "turn-1" {
		t.Errorf("the turn that runs is %q, want turn-1", turn)
	}
	told(1, shimwire.LauncherAgent{Turn: "turn-2", Compacting: true})
	if turn := runs.turnOf(worker, c.Session); turn != "" {
		t.Errorf("in a compaction the turn that runs is %q, want none", turn)
	}
	testwait.Receive(t, "the issue is read when a compaction starts", reads)
	end := func(turn string, number uint64) {
		t.Helper()
		if err := runs.TurnEnded(ctx, worker, "pod-1", shimwire.LauncherTurnEnded{ID: turn, Generation: c.Generation, Session: c.Session,
			End: shimwire.LauncherTurnEnd{Turn: turn, Number: number, Reason: launcherwire.EndReasonCompleted, At: time.Now()}}); err != nil {
			t.Fatal(err)
		}
	}
	end("turn-1", 1)
	testwait.Receive(t, "the issue is read when the end of a turn is saved", reads)
}
