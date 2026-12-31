package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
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

	mu       sync.Mutex
	workflow dispatch.WorkflowSnapshot
	ended    []string
}

func (d *readTextDispatch) TaskLaunchText(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	return d.authority.TaskLaunchText(ctx, launch, session, proof)
}

func (d *readTextDispatch) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.workflow, nil
}

func (d *readTextDispatch) SubmitRunReportBody(context.Context, string, string, string, []byte) (dispatch.ReportAnswer, error) {
	return dispatch.ReportAnswer{}, nil
}

func (d *readTextDispatch) DeclareTaskWait(_ context.Context, _, id string, in report.TaskWaitDeclaration) (report.TaskWait, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	wait := report.TaskWait{ID: id, Task: in.Task, Attempt: in.Attempt, Launch: in.Launch, Session: in.Session, WaitingOn: in.WaitingOn, WakeAt: in.WakeAt, Current: true}
	d.workflow.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{TaskWait: &wait}}}
	return wait, nil
}

func (d *readTextDispatch) EndTaskWait(_ context.Context, _, id string, _ report.TaskWaitProof) (report.TaskWait, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.workflow.People = &dispatch.WorkflowPeople{}
	d.ended = append(d.ended, id)
	return report.TaskWait{ID: id}, nil
}

func (d *readTextDispatch) endedWaits() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.ended)
}

type bootedAgent struct {
	t      *testing.T
	st     *store.Store
	board  *readTextDispatch
	runs   *taskwayRuns
	worker claim.Token
	claim  supervise.Claim
	conn   *fake.Conn
	sent   chan notify.Message
	turns  uint64
}

func bootWithAnAgent(t *testing.T) *bootedAgent {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	life, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, conn := readyExecutionWorker(t, rig, life.Epoch, "idles")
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
	b := &bootedAgent{t: t, st: st, runs: runs, worker: worker, claim: c, conn: conn, sent: make(chan notify.Message, 10),
		board: &readTextDispatch{authority: startTaskAuthority{eligible: true, textRead: true, current: rows},
			workflow: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Open: true, Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt,
				TaskKey: "build", TeamRun: take.TeamRun, Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: c.Session}}}}}}}
	began := time.Now()
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: rig.project, releaseMark: &projectRelease{},
		now: func() time.Time { return began.Add(20 * time.Since(began)) }, log: quietLogger(), dispatch: b.board,
		outbox: &outbox{supervisor: rig.sup, reportSender: func(_ context.Context, msg notify.Message) error {
			b.sent <- msg
			return nil
		}}}
	if err := errors.Join(wireAgentReports(runs, b.board, st, quietLogger()), decideAgentRuns(ctx, plan{agentRuns: runs}, rig.sup, w, st)); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *bootedAgent) turn(name string, saved ...string) {
	b.t.Helper()
	tell := func(turn, ended string) {
		b.runs.AgentStateTold(b.worker, "pod-1", b.conn.Sequence(), shimwire.LauncherChild{Generation: b.claim.Generation, PID: 42,
			Agent: &shimwire.LauncherAgent{Session: b.claim.Session, Conversation: b.claim.Session, Turn: turn, Ended: ended}})
	}
	tell(name, "")
	tell("", name)
	b.turns++
	if err := b.runs.TurnEnded(b.t.Context(), b.worker, "pod-1", shimwire.LauncherTurnEnded{ID: name, Generation: b.claim.Generation, Session: b.claim.Session,
		End: shimwire.LauncherTurnEnd{Turn: name, Number: b.turns, Reason: launcherwire.EndReasonCompleted, At: time.Now(), Saved: saved}}); err != nil {
		b.t.Fatal(err)
	}
}

func TestTheBootAsksAnIdleAgentForItsReportAndThenTellsItsArchitect(t *testing.T) {
	t.Parallel()
	b := bootWithAnAgent(t)
	b.turn("turn-1")
	asked := testwait.Receive(t, "the idle agent is asked for its report", b.sent)
	if asked.Target != b.claim.Session || !strings.Contains(asked.Payload, "report-missing") {
		t.Fatalf("the message %+v went out, want the question for a report to %s", asked, b.claim.Session)
	}
	b.turn("turn-2")
	testwait.Eventually(t, "the architect hears of the idle agent", func() bool {
		return len(noticesOfKind(t, b.st.Pool(), custodyTestIssue, "message-refused")) > 0
	})
	if notices := noticesOfKind(t, b.st.Pool(), custodyTestIssue, "message-refused"); len(notices) != 1 || !strings.Contains(notices[0].Reason, custodyTestAttempt) {
		t.Errorf("the notices are %+v, want one that names the attempt", notices)
	}
}

type bootedRunner struct {
	*roleDaemon
	b     *bootedAgent
	takes atomic.Bool
}

func (r *bootedRunner) DeclareWait(ctx context.Context, wait launcherwire.SavedWait) (int, string, error) {
	if !r.takes.Load() {
		return 0, "", agentrun.ErrWaitNotTaken
	}
	file, err := json.Marshal(wait)
	if err != nil {
		return 0, "", err
	}
	return r.b.runs.SendReport(ctx, r.b.worker, file)
}

func (r *bootedRunner) TurnEnded(ctx context.Context, end journal.End) error {
	return r.b.runs.TurnEnded(ctx, r.b.worker, "pod-1", shimwire.LauncherTurnEnded{ID: end.Turn, Generation: r.b.claim.Generation, Session: r.b.claim.Session,
		End: shimwire.LauncherTurnEnd{Turn: end.Turn, Number: end.Number, Reason: end.Reason, At: end.At, Saved: end.Saved}})
}

func (r *bootedRunner) Changed(state agentrun.State) {
	r.b.runs.AgentStateTold(r.b.worker, "pod-1", r.b.conn.Sequence(), shimwire.LauncherChild{Generation: r.b.claim.Generation, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: r.b.claim.Session, Conversation: r.b.claim.Session, Turn: state.Turn, Ended: state.Ended,
			Compacting: state.Compacting}})
	r.roleDaemon.Changed(state)
}

func TestAWaitOnTheLaunchersDiskReachesDispatchAndEndsWithTheNextTurn(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]bool{
		"the daemon takes it at once":                         false,
		"the daemon takes it when the next turn already runs": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := bootWithAnAgent(t)
			r := &bootedRunner{b: b, roleDaemon: &roleDaemon{runs: b.runs, role: b.worker, open: make(chan struct{})}}
			r.takes.Store(!late)
			run := runWorker(t, r)
			run.host.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
				run.save(savedWaitFile(t, func(saved *launcherwire.SavedWait) { saved.Key, saved.Launch = savedReportKey, 1 }))
				return turn.Reply("I wait for my build.")
			})
			if !late {
				testwait.Eventually(t, "the claim says that the agent waits for its own job", b.runsOwnJob(true))
				if ended := b.board.endedWaits(); len(ended) != 0 {
					t.Fatalf("the agent waits, and the daemon ended the waits %q", ended)
				}
			}
			run.host.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
				r.takes.Store(true)
				testwait.Eventually(t, "the wait ends in the next turn", func() bool {
					return slices.Equal(b.board.endedWaits(), []string{savedReportKey})
				})
				return turn.Reply("Done.")
			})
		})
	}
}

func (b *bootedAgent) runsOwnJob(want bool) func() bool {
	return func() bool {
		work, told, err := b.st.ClaimActivity(b.t.Context(), b.worker, b.claim.Generation)
		if err != nil {
			b.t.Fatal(err)
		}
		return told && work.Background == want
	}
}

func TestTheBootHoldsASavedWaitUntilTheNextTurn(t *testing.T) {
	t.Parallel()
	b := bootWithAnAgent(t)
	file := savedWaitFile(t, func(saved *launcherwire.SavedWait) { saved.Launch = 1 })
	if status, body, err := b.runs.SendReport(t.Context(), b.worker, file); err != nil || status != http.StatusOK {
		t.Fatalf("got the status %d, the body %q and the error %v, want that Dispatch took the wait", status, body, err)
	}
	b.turn("turn-1", savedWaitKey)
	testwait.Eventually(t, "the claim says that the agent waits for its own job", b.runsOwnJob(true))
	if ended := b.board.endedWaits(); len(ended) != 0 {
		t.Fatalf("the agent waits, and the daemon ended the waits %q", ended)
	}
	b.turn("turn-2")
	testwait.Eventually(t, "the claim says that nothing of the agent runs", b.runsOwnJob(false))
	if ended := b.board.endedWaits(); !slices.Equal(ended, []string{savedWaitKey}) {
		t.Errorf("after the next turn the daemon ended the waits %q, want %s", ended, savedWaitKey)
	}
}
