package daemon

import (
	"context"
	"errors"
	"slices"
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

type bootedRuns struct {
	t       *testing.T
	sup     *supervisor
	st      *store.Store
	w       *workflowRuntime
	runs    *taskwayRuns
	worker  claim.Token
	machine *supervise.Machine
	conn    *fake.Conn
	pod     string
	reads   chan string
	dated   int
}

func newBootedRuns(t *testing.T) *bootedRuns {
	t.Helper()
	ctx := t.Context()
	_, _, w, st, _ := decideRig(t)
	rig := newIssueRig(t)
	sup := rig.sup
	rig.sup.store, rig.sup.deps.Store = st, st
	life, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, conn := readyExecutionWorker(t, rig, life.Epoch, "waits")
	c := machine.View().Claim
	registry := taskway.NewRegistry()
	registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
	reads := make(chan string, 10)
	w.log, w.life, w.records = quietLogger(), ctx, record.NewStore()
	w.taskIssues, err = newTaskIssueQueue(w, missedCancellationSnapshots{snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}},
		func(_ context.Context, snapshot dispatch.WorkflowSnapshot) error {
			reads <- snapshot.Issue
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	r := &bootedRuns{t: t, sup: sup, st: st, w: w, worker: worker, machine: machine, conn: conn, pod: "pod-1", reads: reads}
	r.boots(registry, newTaskwayRuns(), nil)
	return r
}

// boots takes the daemon through its start as far as decideAgentRuns. What a launcher says early comes before that.
func (r *bootedRuns) boots(registry *taskway.Registry, runs *taskwayRuns, early func()) {
	r.t.Helper()
	r.runs = runs
	runs.serve(taskway.NewAgents(), registry, r.sup.post, r.st, time.Now, quietLogger())
	r.w.outbox = &outbox{supervisor: r.sup, reportSender: func(context.Context, notify.Message) error { return nil }}
	if early != nil {
		early()
	}
	r.dated += len(runs.datesOwed)
	if err := decideAgentRuns(r.t.Context(), plan{agentRuns: runs}, r.sup, r.w, r.st); err != nil {
		r.t.Fatal(err)
	}
	runs.mu.Lock()
	defer runs.mu.Unlock()
	date := runs.dateWork
	runs.dateWork = func(token claim.Token) {
		r.dated++
		date(token)
	}
}

func (r *bootedRuns) restarts() {
	r.t.Helper()
	r.restartsWhile(nil)
}

func (r *bootedRuns) restartsWhile(early func()) {
	r.t.Helper()
	ctx := r.t.Context()
	r.taken()
	generation := r.machine.View().Claim.Generation
	if err := r.st.RecordTaskwayRun(ctx, store.TaskwayRun{Claim: r.worker, Generation: generation}, time.Now()); err != nil {
		r.t.Fatal(err)
	}
	old := r.sup
	old.stop()
	claims, err := r.st.LiveClaims(ctx, old.project)
	if err != nil {
		r.t.Fatal(err)
	}
	claims = slices.DeleteFunc(claims, func(c supervise.Claim) bool { return c.Token != r.worker })
	if len(claims) != 1 {
		r.t.Fatalf("UNKNOWN: the store holds %d live claims of %s, want the one that the daemon restores", len(claims), r.worker)
	}
	claims[0].Locator = agentPodLocator(r.worker, generation)
	r.pod = claims[0].Locator.LauncherID()
	r.sup = newSupervisor(ctx, r.st, old.project, "LEGION", r.t.TempDir(), quietLogger())
	r.sup.deps = old.deps
	r.t.Cleanup(r.sup.stop)
	registry, runs := taskway.NewRegistry(), newTaskwayRuns()
	if err := restoreAgentRuns(ctx, r.st, claims, registry, runs); err != nil {
		r.t.Fatal(err)
	}
	r.boots(registry, runs, early)
	if _, err := r.sup.restore(ctx, claims); err != nil {
		r.t.Fatal(err)
	}
	r.machine, _ = r.sup.supervisedMachine(r.worker)
	runs.pumping()
}

func (r *bootedRuns) told(connection uint64, agent shimwire.LauncherAgent) {
	c := r.machine.View().Claim
	agent.Session, agent.Conversation = c.Session, c.Session
	r.conn.SetStreaming(agent.Turn != "")
	r.runs.AgentStateTold(r.worker, r.pod, connection, shimwire.LauncherChild{Generation: c.Generation, PID: 42, Agent: &agent})
}

func (r *bootedRuns) tellsEnd(end shimwire.LauncherTurnEnd) error {
	c := r.machine.View().Claim
	end.At = time.Now()
	return r.runs.TurnEnded(r.t.Context(), r.worker, r.pod, shimwire.LauncherTurnEnded{ID: end.Turn, Generation: c.Generation, Session: c.Session, End: end})
}

func (r *bootedRuns) ended(end shimwire.LauncherTurnEnd) {
	r.t.Helper()
	if err := r.tellsEnd(end); err != nil {
		r.t.Fatal(err)
	}
}

// endsAgain sends the end of a turn a second time while the daemon still saves the first one.
type endsAgain struct {
	taskwayRunRecorder
	again func()
}

func (e *endsAgain) SaveTurnEnd(ctx context.Context, token claim.Token, ended shimwire.LauncherTurnEnded, at time.Time) (bool, error) {
	saved, err := e.taskwayRunRecorder.SaveTurnEnd(ctx, token, ended, at)
	if again := e.again; again != nil {
		e.again = nil
		again()
	}
	return saved, err
}

func (r *bootedRuns) endedTwiceAtOnce(end shimwire.LauncherTurnEnd) {
	r.t.Helper()
	came := false
	r.runs.recorder = &endsAgain{taskwayRunRecorder: r.runs.recorder, again: func() { came = true; r.ended(end) }}
	r.ended(end)
	if !came {
		r.t.Fatal("UNKNOWN: the end did not come a second time while the daemon saved the first one")
	}
}

func (r *bootedRuns) moved() time.Time {
	r.t.Helper()
	step, err := r.st.ClaimStep(r.t.Context(), r.worker)
	if err != nil {
		r.t.Fatal(err)
	}
	return step.TurnStartedAt
}

func (r *bootedRuns) taken() {
	r.t.Helper()
	taken := make(chan struct{})
	r.sup.drained(r.worker, taken)
	testwait.Receive(r.t, "the claim's machine takes what the daemon heard", taken)
}

func TestTheBootReadsTheIssueAgainWhenATurnCanHaveEndedAWait(t *testing.T) {
	t.Parallel()
	r := newBootedRuns(t)
	w, runs, worker, reads, told := r.w, r.runs, r.worker, r.reads, r.told
	c := r.machine.View().Claim
	if w.outbox.agentRuns != runs {
		t.Error("the sender of a wait's message cannot see the turns of the agents")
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
	told(1, shimwire.LauncherAgent{Turn: "turn-3", Unasked: true})
	if turn := runs.turnOf(worker, c.Session); turn != "" {
		t.Errorf("the turn that runs is %q while it has asked the model nothing, want none", turn)
	}
	testwait.Receive(t, "the issue is read when a turn starts that has asked the model nothing", reads)
	told(1, shimwire.LauncherAgent{Turn: "turn-3"})
	if turn := runs.turnOf(worker, c.Session); turn != "turn-3" {
		t.Errorf("the turn that runs is %q after it asked the model, want turn-3", turn)
	}
	testwait.Receive(t, "the issue is read when the turn first asks the model", reads)
	r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonCompleted})
	testwait.Receive(t, "the issue is read when the end of a turn is saved", reads)
}

func TestANewDaemonLearnsFromTheLauncherWhetherTheAgentOwesATurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		says *bool
		owes bool
	}{
		"the turn before the compaction was interrupted":                  {says: new(true), owes: true},
		"the turn before the compaction completed while no daemon ran":    {says: new(false)},
		"the launcher is from before the word, so the stored value stays": {owes: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBootedRuns(t)
			owes := func() bool { return r.machine.View().Claim.SessionRun.OwesTurn() }
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", OwesTurn: new(true)})
			r.taken()
			if !owes() {
				t.Fatal("the agent owes no turn after its launcher said that it does")
			}
			r.restarts()
			r.told(2, shimwire.LauncherAgent{Turn: "turn-2", Compacting: true, OwesTurn: tc.says})
			r.taken()
			if got := owes(); got != tc.owes {
				t.Errorf("the agent owes a turn: %t, want %t", got, tc.owes)
			}
		})
	}
}

func TestTheEndOfATurnThatTheStoppingDaemonCannotTakeIsSentAgain(t *testing.T) {
	t.Parallel()
	r := newBootedRuns(t)
	r.told(1, shimwire.LauncherAgent{Turn: "turn-1"})
	r.taken()
	c := r.machine.View().Claim
	r.sup.stop()
	err := r.runs.TurnEnded(t.Context(), r.worker, r.pod, shimwire.LauncherTurnEnded{ID: "turn-1", Generation: c.Generation, Session: c.Session,
		End: shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonCompleted, At: time.Now()}})
	if err == nil {
		t.Error("the daemon confirmed the end of a turn that no claim has taken, so the launcher never sends it again")
	}
}

func TestTheEndOfATurnThatComesBeforeTheBootHasItsClaimsIsSentAgain(t *testing.T) {
	t.Parallel()
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), func(claim.Token, supervise.Event) bool { return false }, &endRecorder{}, time.Now, quietLogger())
	ends := func() error {
		return runs.TurnEnded(t.Context(), "legion-legion-legion-209-tester", "pod-1", shimwire.LauncherTurnEnded{ID: "turn-1", Generation: 1, Session: "ses-1",
			End: shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonCompleted, At: time.Now()}})
	}
	if err := ends(); err == nil {
		t.Error("the daemon confirmed the end of a turn before its claims were back, so the claim keeps the debt of a finished turn")
	}
	runs.pumping()
	if err := ends(); err != nil {
		t.Errorf("after the boot the end of a turn of an agent that no claim holds = %v, want it taken, so that it does not come again for ever", err)
	}
}

// The time since which an issue is quiet counts from the start of the last turn in which its agent worked. A person who looks
// at an agent with a command that Claude Code answers itself moves nothing, and neither does a compaction.
func TestOnlyATurnInWhichTheAgentWorksMovesItsIssue(t *testing.T) {
	t.Parallel()
	completed := launcherwire.EndReasonCompleted
	for name, tc := range map[string]struct {
		do    func(*bootedRuns)
		moves bool
		dates int
	}{
		"a command that asks the model nothing": {do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.told(1, shimwire.LauncherAgent{})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed, Unasked: true})
		}},
		"a compaction": {do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Compacting: true, Unasked: true})
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Compacting: true})
			r.told(1, shimwire.LauncherAgent{})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed, Compaction: true})
		}},
		"a compaction of a launcher that says nothing of requests": {do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Compacting: true})
			r.told(1, shimwire.LauncherAgent{})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed, Compaction: true})
		}},
		"a compaction whose first request the daemon missed": {do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Compacting: true, Unasked: true})
			r.told(2, shimwire.LauncherAgent{})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed, Compaction: true})
		}},
		"a state of an earlier connection comes late": {do: func(r *bootedRuns) {
			r.told(2, shimwire.LauncherAgent{Turn: "turn-2", Unasked: true})
			r.told(1, shimwire.LauncherAgent{Turn: "turn-2"})
		}},
		"a turn that asks the model": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1"})
			r.told(1, shimwire.LauncherAgent{})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn of an earlier launcher": {moves: true, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1"})
			r.told(1, shimwire.LauncherAgent{})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a command that a person stopped": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.told(1, shimwire.LauncherAgent{})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonStopped})
		}},
		"a command that a person stopped, and its end comes before the state": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonStopped})
		}},
		"a turn whose first request the daemon missed": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.told(2, shimwire.LauncherAgent{})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn whose end comes again before the next state": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn whose end comes twice at once after the state that it is over": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.told(1, shimwire.LauncherAgent{})
			r.endedTwiceAtOnce(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn whose end comes twice at once before the next state": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.endedTwiceAtOnce(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn that first asks while no daemon runs": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.restarts()
			r.told(2, shimwire.LauncherAgent{Turn: "turn-1", LastUnasked: "turn-1"})
		}},
		"a turn that first asks while no daemon runs, and then goes on to its end": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.restarts()
			r.told(2, shimwire.LauncherAgent{Turn: "turn-1", LastUnasked: "turn-1"})
			r.told(3, shimwire.LauncherAgent{Turn: "turn-1", LastUnasked: "turn-1"})
			r.told(3, shimwire.LauncherAgent{LastUnasked: "turn-1"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn that first asks while no daemon runs, and the next one hears it before it can save times": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.restartsWhile(func() { r.told(2, shimwire.LauncherAgent{Turn: "turn-1", LastUnasked: "turn-1"}) })
			r.told(2, shimwire.LauncherAgent{LastUnasked: "turn-1"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn that asks and ends while no daemon runs, and the next one hears its end before it can save times": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.restartsWhile(func() {
				r.told(2, shimwire.LauncherAgent{EndsUnsent: true, LastUnasked: "turn-1"})
				if err := r.tellsEnd(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed}); err == nil {
					r.t.Error("the daemon confirmed the end before its claims were back, so the launcher does not send it again")
				}
			})
			r.told(2, shimwire.LauncherAgent{LastUnasked: "turn-1"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn that asks and ends while no daemon runs": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.restarts()
			r.told(2, shimwire.LauncherAgent{Turn: "turn-2", Unasked: true, EndsUnsent: true, LastUnasked: "turn-1"})
			r.told(2, shimwire.LauncherAgent{EndsUnsent: true, LastUnasked: "turn-2"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-2", Number: 2, Reason: completed, Unasked: true})
		}},
		"a turn whose end waits while the daemon restarts": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.told(1, shimwire.LauncherAgent{EndsUnsent: true, LastUnasked: "turn-1"})
			r.restarts()
			r.told(2, shimwire.LauncherAgent{EndsUnsent: true, LastUnasked: "turn-1"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn that asked before the daemon restarts": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", LastUnasked: "turn-1"})
			r.taken()
			testwait.Eventually(r.t, "the daemon saves when the turn first asked", func() bool { return !r.moved().Before(r.machine.View().Claim.LastTurnStart) })
			r.restarts()
			r.told(2, shimwire.LauncherAgent{Turn: "turn-1", LastUnasked: "turn-1"})
			r.told(2, shimwire.LauncherAgent{LastUnasked: "turn-1"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
		"a turn that asked, whose end comes after a compaction and a restart": {moves: true, dates: 1, do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", LastUnasked: "turn-1"})
			r.told(1, shimwire.LauncherAgent{Turn: "turn-2", Compacting: true, EndsUnsent: true, LastUnasked: "turn-1"})
			r.restarts()
			r.told(2, shimwire.LauncherAgent{Turn: "turn-2", Compacting: true, EndsUnsent: true, LastUnasked: "turn-2"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
			r.told(2, shimwire.LauncherAgent{LastUnasked: "turn-2"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-2", Number: 2, Reason: completed, Compaction: true})
		}},
		"a command that ends while no daemon runs, and a later turn asks": {do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.restarts()
			r.told(2, shimwire.LauncherAgent{Turn: "turn-2", EndsUnsent: true, LastUnasked: "turn-1"})
			r.taken()
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed, Unasked: true})
			r.told(2, shimwire.LauncherAgent{LastUnasked: "turn-1"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-2", Number: 2, Reason: completed})
		}},
		"a compaction that first asks while no daemon runs": {do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Compacting: true, Unasked: true})
			r.restarts()
			r.told(2, shimwire.LauncherAgent{Turn: "turn-1", Compacting: true, LastUnasked: "turn-1"})
			r.told(2, shimwire.LauncherAgent{LastUnasked: "turn-1"})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed, Compaction: true})
		}},
		"a turn of an earlier launcher that first asks while no daemon runs": {do: func(r *bootedRuns) {
			r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Unasked: true})
			r.restarts()
			r.told(2, shimwire.LauncherAgent{Turn: "turn-1"})
			r.taken()
			r.told(2, shimwire.LauncherAgent{})
			r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBootedRuns(t)
			before := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
			if held, err := r.st.PutClaimStep(t.Context(), r.worker, supervise.StepRecord{TurnStartedAt: before}); err != nil || !held {
				t.Fatalf("save the start of the last turn with work: %t, %v", held, err)
			}
			tc.do(r)
			if r.dated != tc.dates {
				t.Errorf("the daemon dated the work %d times, want %d", r.dated, tc.dates)
			}
			if tc.moves {
				testwait.Eventually(t, "the turn moves the issue", func() bool { return r.moved().After(before) })
				return
			}
			r.taken()
			if start := r.machine.View().Claim.LastTurnStart; start.IsZero() {
				t.Fatal("UNKNOWN: the claim's machine took no start of a turn, so this case sees nothing")
			}
			if at := r.moved(); !at.Equal(before) {
				t.Errorf("the issue moved at %s, want it left at %s", at, before)
			}
		})
	}
}

func TestAnIssueStaysQuietThroughACompactionAndACommandUntilTheFirstRequestToTheModel(t *testing.T) {
	t.Parallel()
	r := newBootedRuns(t)
	before := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if held, err := r.st.PutClaimStep(t.Context(), r.worker, supervise.StepRecord{At: before, TurnStartedAt: before}); err != nil || !held {
		t.Fatalf("save the last turn with work: %t, %v", held, err)
	}
	quiet := func(when string) {
		t.Helper()
		r.taken()
		step, err := r.st.ClaimStep(t.Context(), r.worker)
		if err != nil || !step.TurnStartedAt.Equal(before) || !step.At.Equal(before) {
			t.Errorf("%s the record of the work is %+v, %v, want both times left at %s", when, step, err, before)
		}
	}
	working := func(when string) {
		t.Helper()
		r.taken()
		if c := r.machine.View().Claim; c.State != supervise.StateWorking {
			t.Errorf("%s the claim is %s, want it working while the turn runs", when, c.State)
		}
	}
	completed := launcherwire.EndReasonCompleted
	r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Compacting: true, Unasked: true})
	r.told(1, shimwire.LauncherAgent{Turn: "turn-1", Compacting: true})
	working("in the compaction")
	quiet("in the compaction")
	r.told(1, shimwire.LauncherAgent{})
	r.ended(shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: completed, Compaction: true})
	r.told(1, shimwire.LauncherAgent{Turn: "turn-2", Unasked: true})
	working("in the command")
	r.told(1, shimwire.LauncherAgent{})
	r.ended(shimwire.LauncherTurnEnd{Turn: "turn-2", Number: 2, Reason: completed, Unasked: true})
	quiet("after the command")
	r.told(1, shimwire.LauncherAgent{Turn: "turn-3", Unasked: true})
	quiet("before the first request to the model")
	if r.dated != 0 {
		t.Errorf("the daemon dated the work %d times before the first request to the model, want none", r.dated)
	}
	r.told(1, shimwire.LauncherAgent{Turn: "turn-3"})
	testwait.Eventually(t, "the first request to the model moves the issue", func() bool { return r.moved().After(before) })
	worked := r.moved()
	r.told(1, shimwire.LauncherAgent{})
	r.ended(shimwire.LauncherTurnEnd{Turn: "turn-3", Number: 3, Reason: completed})
	r.taken()
	if at := r.moved(); r.dated != 1 || !at.Equal(worked) {
		t.Errorf("the turn moved the issue %d times, to %s and then to %s, want once", r.dated, worked, at)
	}
}
