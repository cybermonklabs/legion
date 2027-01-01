package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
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

func TestDecideAgentRunsTurnsTheUnwiredAnswerIntoTheChecks(t *testing.T) {
	t.Parallel()
	p, sup, w, st, token := decideRig(t)
	unwired := p.agentRuns.StartTask(t.Context(), token, "pod-1", shimwire.LauncherStartTask{ID: "ask-0", Generation: 1, Session: "ses-1"})
	if unwired.State != shimwire.StartTaskWait || !strings.Contains(unwired.Reason, "does not decide") {
		t.Fatalf("control: before the boot wires them the answer = %+v, want wait with the unwired reason", unwired)
	}
	if err := decideAgentRuns(t.Context(), p, sup, w, st); err != nil {
		t.Fatalf("wire the agent runs at the boot: %v", err)
	}
	wired := p.agentRuns.StartTask(t.Context(), token, "pod-1", shimwire.LauncherStartTask{ID: "ask-1", Generation: 1, Session: "ses-1"})
	if wired.State == shimwire.StartTaskWait && strings.Contains(wired.Reason, "does not decide") {
		t.Fatalf("after the boot the answer = %+v, want the checks to run, not the unwired reason", wired)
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

// TestABootedDaemonAnswersMayIStartWithItsChecks is the one test that fails when nobody calls
// decideAgentRuns in the daemon's boot: it asks the runs of a daemon that booted for real.
func TestABootedDaemonAnswersMayIStartWithItsChecks(t *testing.T) {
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
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	answer := runs.StartTask(t.Context(), token, "pod-1", shimwire.LauncherStartTask{ID: "ask-boot", Generation: 1, Session: "ses-boot"})
	if answer.Reason == startTaskUnwired {
		t.Fatalf("the booted daemon answers %+v, want its checks: nobody gave the runs what they decide with", answer)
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

func TestTheBootGivesTheNoticesWhatEachLauncherSays(t *testing.T) {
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
		Agent: &shimwire.LauncherAgent{Session: c.Session, Conversation: c.Session, WantsTask: true}})
	sent := make(chan notify.Message, 10)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: rig.project, releaseMark: &projectRelease{},
		log: quietLogger(), dispatch: &readTextDispatch{authority: startTaskAuthority{eligible: true, textRead: true, current: rows}},
		outbox: &outbox{supervisor: rig.sup, reportSender: func(_ context.Context, msg notify.Message) error {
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
	case <-time.After(time.Minute):
		t.Fatal("the launcher says that its agent waits for a task it read, and after a minute no message went out")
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
