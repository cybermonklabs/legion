package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type idleTaskDispatch struct {
	commandTaskConfirmation
	dispatch.TaskIssueClient
	mu       sync.Mutex
	snapshot dispatch.WorkflowSnapshot
}

func (d *idleTaskDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != d.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("read %s, want %s", issue, d.snapshot.Issue)
	}
	return d.snapshot, nil
}

func (d *idleTaskDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	return d.commandTaskConfirmation.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
}

type idleTaskRig struct {
	t        *testing.T
	st       *store.Store
	r        *issueRig
	w        *workflowRuntime
	registry *taskway.Registry
	runs     *taskwayRuns
	worker   claim.Token
	machine  *supervise.Machine
	conn     *fake.Conn
	launch   store.SavedTaskLaunch
	passes   chan error
	idles    *atomic.Int64
}

// countIdleReports hands each durable state that sup reports on to w, and counts the idle ones.
func countIdleReports(sup *supervisor, w *workflowRuntime) *atomic.Int64 {
	idles := &atomic.Int64{}
	sup.OnDurableState(func(c supervise.Claim, state supervise.ClaimState) {
		if state == supervise.StateIdle {
			idles.Add(1)
		}
		w.claimDurableState(c, state)
	})
	return idles
}

func newIdleTaskRig(t *testing.T, previous bool) *idleTaskRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = taskLeftSpecs{Specs: r.sup.deps.Specs, repository: ghrepo.MustParse("acme/widgets")}
	registry := taskway.NewRegistry()
	r.sup.deps.AgentRun = func(token claim.Token, generation uint64) bool {
		run, ok := registry.AgentRun(token)
		return ok && run.Generation == generation
	}
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, machine, conn := readyExecutionWorker(t, r, life.Epoch, "same-agent")
	c := machine.Claim()
	registry.Ordered(worker, taskway.Run{Generation: c.Generation, PodUID: "pod-1"})
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if previous {
		old, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "previous", Attempt: "4be61017-a103-4c32-9f86-c7dc849da3fb", Launch: 1}, take.TeamRun, worker)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.BindTaskProcess(ctx, old, c.Generation); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskSession(ctx, old, c.Session); err != nil {
			t.Fatal(err)
		}
	}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: "build", Agent: "same-agent", Role: "implementer", Repository: "acme/widgets"}}
	slot := dispatch.WorkflowTaskSlot{ID: "build", Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	client := &idleTaskDispatch{commandTaskConfirmation: commandTaskConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}},
		snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: 6, Attempts: []dispatch.WorkflowAttempt{attempt}, Tasks: []dispatch.WorkflowTaskSlot{slot}}}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, r.sup.post, st, time.Now, quietLogger())
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, life: ctx, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, agentRuns: runs, agentProgramRole: func(claim.Role) bool { return true }, log: quietLogger(), now: time.Now}
	passes := make(chan error, 8)
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		err := w.launchSelectedTask(ctx, snapshot, snapshot.Tasks[0])
		passes <- err
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.life, w.taskIssues = ctx, queue
	idles := countIdleReports(r.sup, w)
	runs.decide(st, func(claim.Token) (supervise.Claim, bool) { return machine.Claim(), true }, givesWork, &startTaskAuthority{eligible: true})
	return &idleTaskRig{t: t, st: st, r: r, w: w, registry: registry, runs: runs, worker: worker, machine: machine, conn: conn, launch: launch, passes: passes, idles: idles}
}

func (r *idleTaskRig) passWhileWorking(delivery string) {
	r.t.Helper()
	if err := r.machine.Handle(r.t.Context(), supervise.StreamTurnStart{Claim: r.worker, DeliveryID: delivery}); err != nil {
		r.t.Fatal(err)
	}
	if !r.w.taskClaimObservation(r.machine.Claim(), supervise.StateReady) {
		r.t.Fatal("observation did not recognize the reserved task claim")
	}
	if err := testwait.ReceiveWithin(r.t, time.Second*3, "the task pass during the turn", "the real observation must run the issue queue", r.passes); err != nil {
		r.t.Fatal(err)
	}
	row, err := r.st.ReadTaskLaunch(r.t.Context(), r.launch.TaskLaunch, r.launch.TeamRun)
	if err != nil || row.Session != "" || row.ProcessGeneration != 0 {
		r.t.Fatalf("working pass bound the launch: %+v, %v", row, err)
	}
}

func (r *idleTaskRig) report(launch store.SavedTaskLaunch) {
	client := r.w.dispatch.(*idleTaskDispatch)
	client.mu.Lock()
	defer client.mu.Unlock()
	client.snapshot.Attempts = append(client.snapshot.Attempts, dispatch.WorkflowAttempt{
		ID: launch.Attempt, TaskKey: launch.Task, TeamRun: launch.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: launch.Task, Agent: "same-agent", Role: "implementer", Repository: "acme/widgets"},
		Report: &report.Receipt{ID: "report-of-" + launch.Task, Issue: launch.Issue, Run: launch.Attempt, Launch: launch.Launch,
			Session: launch.Session, Status: report.Accepted},
	})
}

func (r *idleTaskRig) wantBoundAfterTurn() {
	r.t.Helper()
	if err := testwait.ReceiveWithin(r.t, time.Second*3, "the idle observation's task pass", "ending the turn alone must wake the issue queue", r.passes); err != nil {
		r.t.Fatal(err)
	}
	row, err := r.st.ReadTaskLaunch(r.t.Context(), r.launch.TaskLaunch, r.launch.TeamRun)
	c := r.machine.Claim()
	if err != nil || row.Session != c.Session || row.ProcessGeneration != c.Generation || c.Pending != nil {
		r.t.Fatalf("idle observation left launch %+v, claim %+v, err %v", row, c, err)
	}
}

func TestATaskMadeCurrentDuringAnAgentTurnBindsAtTheIdleObservation(t *testing.T) {
	t.Parallel()
	r := newIdleTaskRig(t, true)
	r.passWhileWorking("")
	if err := r.machine.Handle(t.Context(), supervise.StreamTurnEnd{Claim: r.worker}); err != nil {
		t.Fatal(err)
	}
	r.wantBoundAfterTurn()
}

// TestATaskMadeCurrentDuringTheTurnOfTheTaskBeforeItBindsOnceThatOneEnded: an agent works on a task
// that names its launch when its next task becomes current, and reports the task it works on. The turn
// ends and the prompt's result comes, in either order, and nothing else happens on the issue. The claim
// reports idle once, and the next task is bound to the agent.
func TestATaskMadeCurrentDuringTheTurnOfTheTaskBeforeItBindsOnceThatOneEnded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		agentRun, endFirst bool
	}{
		{"the turn ends, then its result", false, true},
		{"the result comes first", false, false},
		{"an agent run: the turn ends, then its result", true, true},
		{"an agent run: the result comes first", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newIdleTaskRig(t, true)
			if !row.agentRun {
				r.registry.Forget(r.worker)
			}
			before, err := r.st.ReadTaskLaunch(t.Context(), claim.TaskLaunch{Issue: custodyTestIssue, Task: "previous", Attempt: "4be61017-a103-4c32-9f86-c7dc849da3fb", Launch: 1}, r.launch.TeamRun)
			if err != nil {
				t.Fatal(err)
			}
			handle := func(ev supervise.Event) {
				t.Helper()
				if err := r.machine.Handle(t.Context(), ev); err != nil {
					t.Fatalf("%T: %v", ev, err)
				}
			}
			named := before.TaskLaunch
			handle(supervise.RequestDeliver{Claim: r.worker, ID: before.BindingID, Task: "Do the task before it.", TaskLaunch: &named, TaskLaunchProof: before.TaskLaunchProof})
			r.passWhileWorking(before.BindingID)
			if c := r.machine.Claim(); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ID != before.BindingID {
				t.Fatalf("the agent is %s holding %+v, want it at work on the task before", c.State, c.Pending)
			}
			r.report(before)

			ends := []supervise.Event{
				supervise.StreamPromptResult{Claim: r.worker, DeliveryID: before.BindingID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted},
				supervise.StreamTurnEnd{Claim: r.worker},
			}
			if row.endFirst {
				ends[0], ends[1] = ends[1], ends[0]
			}
			for _, end := range ends {
				handle(end)
			}
			if n := r.idles.Load(); n != 1 {
				t.Fatalf("the end of the task reported the claim idle %d times, want once", n)
			}

			testwait.Eventually(t, "the next task to be bound to the idle agent", func() bool {
				select {
				case err := <-r.passes:
					if err != nil {
						t.Fatalf("the task pass of the idle agent: %v", err)
					}
				default:
				}
				next, err := r.st.ReadTaskLaunch(t.Context(), r.launch.TaskLaunch, r.launch.TeamRun)
				if err != nil {
					t.Fatal(err)
				}
				return next.Session == r.machine.Claim().Session && next.ProcessGeneration == r.machine.Claim().Generation
			})
		})
	}
}

func TestANewAgentTurnBeforeTheTaskPassBindsAtItsIdleObservation(t *testing.T) {
	t.Parallel()
	r := newIdleTaskRig(t, false)
	r.passWhileWorking("")
	if err := r.machine.Handle(t.Context(), supervise.StreamTurnEnd{Claim: r.worker}); err != nil {
		t.Fatal(err)
	}
	r.wantBoundAfterTurn()
}

func TestStartTaskWaitsForItsReservedLaunchBeforeTheSessionBinds(t *testing.T) {
	t.Parallel()
	r := newIdleTaskRig(t, false)
	r.passWhileWorking("")
	c := r.machine.Claim()
	answer := r.runs.StartTask(t.Context(), r.worker, "pod-1", shimwire.LauncherStartTask{ID: "reserved", Generation: c.Generation, Session: c.Session})
	if answer.State != shimwire.StartTaskWait || answer.Reason == "" || answer.Launch != nil {
		t.Fatalf("reserved launch answer %+v, want wait with no launch", answer)
	}
	if !strings.Contains(answer.Reason, "End your turn now.") || strings.Contains(strings.ToLower(answer.Reason), "ask again") {
		t.Fatalf("reserved launch reason %q must tell the agent to end its turn without asking again", answer.Reason)
	}
	for _, ask := range []shimwire.LauncherStartTask{
		{ID: "earlier-run", Generation: c.Generation - 1, Session: c.Session},
		{ID: "other-session", Generation: c.Generation, Session: "someone-else"},
	} {
		if answer := r.runs.StartTask(t.Context(), r.worker, "pod-1", ask); answer.State != shimwire.StartTaskNone {
			t.Fatalf("a foreign run found the reserved launch: %+v", answer)
		}
	}
	other, err := claim.AgentToken(r.r.project, custodyTestIssue, "other-agent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(t.Context(), `update task_agent_launches set claim_token = $1 where binding_id = $2::uuid`, other, r.launch.BindingID); err != nil {
		t.Fatal(err)
	}
	if answer := r.runs.StartTask(t.Context(), r.worker, "pod-1", shimwire.LauncherStartTask{ID: "other-claim", Generation: c.Generation, Session: c.Session}); answer.State != shimwire.StartTaskNone {
		t.Fatalf("another claim's reservation kept this run waiting: %+v", answer)
	}
}

func TestARestartThatFindsTheAgentTurnEndedBindsAtTheIdleObservation(t *testing.T) {
	t.Parallel()
	r := newIdleTaskRig(t, false)
	r.passWhileWorking("")
	r.r.sup.stop()
	restarted := newIssueRig(t)
	restarted.sup.store, restarted.sup.deps.Store = r.st, r.st
	restarted.sup.deps.Specs = r.r.sup.deps.Specs
	restarted.sup.deps.AgentRun = r.r.sup.deps.AgentRun
	restarted.conns.Register(r.worker, r.conn)
	m, release, found, err := restarted.sup.MachineOf(t.Context(), r.worker)
	if err != nil || !found {
		t.Fatalf("restart found=%t err=%v", found, err)
	}
	defer release()
	r.machine = m
	r.w.outbox.supervisor = restarted.sup
	restarted.sup.OnDurableState(r.w.claimDurableState)
	if err := m.Handle(t.Context(), supervise.StreamHello{Claim: r.worker, Generation: m.Claim().Generation}); err != nil {
		t.Fatal(err)
	}
	r.wantBoundAfterTurn()
}

func TestAnIdleAgentObservationBindsItsReservedTask(t *testing.T) {
	t.Parallel()
	r := newIdleTaskRig(t, false)
	if !r.w.taskClaimObservation(r.machine.Claim(), supervise.StateIdle) {
		t.Fatal("idle observation ignored its task claim")
	}
	r.wantBoundAfterTurn()
}

type unreachedLauncherRuntime struct {
	*fake.Runtime
	away  atomic.Bool
	tries atomic.Int64
}

func (r *unreachedLauncherRuntime) LauncherMissed(context.Context, string, runtime.Locator) bool {
	r.tries.Add(1)
	return r.away.Load()
}

func (*unreachedLauncherRuntime) ReplaceFrozenPod(context.Context, string, string) (*runtime.FrozenPodHolds, error) {
	return nil, nil
}

func (*unreachedLauncherRuntime) FrozenAgainSettled(context.Context, string, string) error {
	return nil
}

func TestATaskForAnIdleAgentWaitsWhileItsLauncherIsNotReached(t *testing.T) {
	t.Parallel()
	r := newIdleTaskRig(t, false)
	pods := &unreachedLauncherRuntime{Runtime: r.r.rt}
	pods.away.Store(true)
	r.r.sup.deps.Runtime = pods
	unbound := func(when string) {
		t.Helper()
		row, err := r.st.ReadTaskLaunch(t.Context(), r.launch.TaskLaunch, r.launch.TeamRun)
		if err != nil || row.Session != "" || row.ProcessGeneration != 0 {
			t.Fatalf("%s the task is bound to an agent that cannot be reached: %+v, %v", when, row, err)
		}
		if !r.w.taskIssues.owesRetry() {
			t.Fatalf("%s the issue is not in the queue for another try", when)
		}
	}
	if !r.w.taskClaimObservation(r.machine.Claim(), supervise.StateIdle) {
		t.Fatal("idle observation ignored its task claim")
	}
	if err := testwait.Receive(t, "the first try to give the task", r.passes); err != nil {
		t.Fatal(err)
	}
	unbound("after the first try")
	r.w.taskIssues.retry(t.Context())
	if err := testwait.Receive(t, "the second try to give the task", r.passes); err != nil {
		t.Fatal(err)
	}
	unbound("after the second try")
	if tries := pods.tries.Load(); tries != 2 {
		t.Fatalf("the runtime counted %d tries, want 2", tries)
	}
	pods.away.Store(false)
	r.w.taskIssues.retry(t.Context())
	r.wantBoundAfterTurn()
}
