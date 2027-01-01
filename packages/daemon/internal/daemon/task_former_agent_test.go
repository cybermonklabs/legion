package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

const (
	formerAgentOtherAttempt = "0b8d6f7e-1c55-4b0f-8f0e-6a1f5d2c9b34"
	formerAgentNextAttempt  = "5c1f0c1e-6a0e-4a53-9a1c-3f5d8b7e2a61"
)

type formerAgentClient struct{ commandTaskConfirmation }

func (c *formerAgentClient) ConfirmTaskLaunch(ctx context.Context, issue, _ string, number uint64, binding report.Binding) (report.Confirmation, error) {
	return c.commandTaskConfirmation.ConfirmTaskLaunch(ctx, issue, custodyTestAttempt, number, binding)
}

// formerAgentRig is a task whose agent sent its report and is still in its turn, and whose next
// attempt the plan gives to another agent. With runs, the launcher runs the agent, which reads its
// task from Dispatch: the claim holds no delivery that names the task of the turn.
type formerAgentRig struct {
	*issueRig
	st       *store.Store
	w        *workflowRuntime
	client   *formerAgentClient
	team     string
	snapshot dispatch.WorkflowSnapshot
	former   store.SavedTaskLaunch
	machine  *supervise.Machine
	conn     *fake.Conn
	runs     *taskway.Registry
	reads    issueReads
}

func newFormerAgentRig(t *testing.T, agent, next string) *formerAgentRig {
	t.Helper()
	return formerAgentRigWith(t, agent, next, nil)
}

func formerAgentRigWith(t *testing.T, agent, next string, runs *taskway.Registry) *formerAgentRig {
	t.Helper()
	r := formerAgentIssue(t, agent, runs)
	r.former, r.machine = r.startTurn(t, 0)
	r.giveNext(agent, next)
	return r
}

// formerAgentIssue is the rig before the task's first start.
func formerAgentIssue(t *testing.T, agent string, runs *taskway.Registry) *formerAgentRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := &formerAgentRig{issueRig: newIssueRig(t), st: st, runs: runs}
	r.sup.store, r.sup.deps.Store, r.sup.deps.Specs = st, st, stopReplacementSpecs{}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil || st.RecordTaskTake(ctx, take, custodyTestAttempt) != nil {
		t.Fatalf("take the task: %v", err)
	}
	r.team = take.TeamRun
	r.client = &formerAgentClient{commandTaskConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}}
	r.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: r.client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: r.sup}}
	r.w.log, r.w.issueReconcileWake = quietLogger(), make(chan struct{}, 1)
	r.reads = issueReads{read: make(chan string, 16)}
	if r.w.taskIssues, err = newTaskIssueQueue(r.w, r.reads, nil); err != nil {
		t.Fatal(err)
	}
	r.w.taskIssues.life = t.Context()
	if runs != nil {
		r.w.agentProgramRole = func(claim.Role) bool { return true }
		r.w.agentRuns = newTaskwayRuns()
		r.w.agentRuns.serve(taskway.NewAgents(), runs, r.sup.post, st, time.Now, quietLogger())
	}
	r.snapshot = stopReplacementSnapshot(take.TeamRun, false)
	r.snapshot.Repository, r.snapshot.Attempts[0].Definition.Agent = new("acme/widgets"), agent
	return r
}

// giveNext has the former agent's report in Dispatch, and the task's next attempt with the next agent.
func (r *formerAgentRig) giveNext(agent, next string) {
	after := stopReplacementSnapshot(r.team, true)
	after.Repository = r.snapshot.Repository
	after.Attempts[0].Definition.Agent, after.Attempts[1].Definition.Agent = agent, next
	after.Attempts[0].Launches[0].Agent = agent
	r.report(&after.Attempts[0], r.former)
	after.Attempts[1].Previous, after.Attempts[1].Launches = custodyTestAttempt, nil
	r.snapshot = after
}

// startTurn runs one task of the snapshot until its agent is in the turn of that task.
func (r *formerAgentRig) startTurn(t *testing.T, task int) (store.SavedTaskLaunch, *supervise.Machine) {
	t.Helper()
	ctx := t.Context()
	slot := r.snapshot.Tasks[task]
	if err := r.run(t, task); err != nil {
		t.Fatal(err)
	}
	launch, _, err := r.st.LatestTaskLaunch(ctx, custodyTestIssue, slot.Key, slot.Attempt)
	m, exists := r.sup.Machine(launch.Claim)
	if err != nil || !exists {
		t.Fatalf("the launch %+v has no worker: %v", launch, err)
	}
	turn := supervise.StreamTurnStart{Claim: launch.Claim, DeliveryID: launch.BindingID}
	if r.runs != nil {
		r.runs.Ordered(launch.Claim, taskway.Run{Generation: m.View().Claim.Generation, PodUID: "pod-1"})
		turn.DeliveryID = ""
	}
	if r.conn == nil {
		r.conn = fake.NewConn()
		r.conns.Register(launch.Claim, r.conn)
		r.sayReady(launch.Claim, m)
		if err := r.run(t, task); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Returns(t, "the delivery of "+slot.Key, m.Wait)
	if err := m.Handle(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if pending := m.View().Claim.Pending; (pending == nil) != (r.runs != nil) {
		t.Fatalf("in the turn the claim holds the delivery %+v, and the launcher runs the agent: %t", pending, r.runs != nil)
	}
	launch, _, err = r.st.LatestTaskLaunch(ctx, custodyTestIssue, slot.Key, slot.Attempt)
	if err != nil || launch.ProcessLocator == nil || m.View().Claim.State != supervise.StateWorking {
		t.Fatalf("the agent is not in its turn: launch %+v, claim %+v, %v", launch, m.View().Claim, err)
	}
	return launch, m
}

func (r *formerAgentRig) endTurn(t *testing.T, launch store.SavedTaskLaunch) {
	t.Helper()
	events := []supervise.Event{supervise.StreamTurnEnd{Claim: launch.Claim}}
	if r.runs == nil {
		events = append(events, supervise.StreamPromptResult{Claim: launch.Claim, DeliveryID: launch.BindingID, AgentInvoked: true})
	}
	for _, ev := range events {
		if err := r.machine.Handle(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Returns(t, "the turn to end", r.machine.Wait)
}

func (r *formerAgentRig) report(a *dispatch.WorkflowAttempt, launch store.SavedTaskLaunch) {
	a.Report = &report.Receipt{ID: "report-" + launch.Task, Issue: custodyTestIssue, Run: launch.Attempt, Launch: 1,
		Session: launch.Session, Status: report.Accepted}
}

// giveOther gives the former agent another task of the issue and starts its turn.
func (r *formerAgentRig) giveOther(t *testing.T) store.SavedTaskLaunch {
	t.Helper()
	r.endTurn(t, r.former)
	take, err := r.st.ReserveTaskTake(t.Context(), custodyTestIssue, "docs", 5)
	if err != nil || r.st.RecordTaskTake(t.Context(), take, formerAgentOtherAttempt) != nil {
		t.Fatalf("take the other task: %v", err)
	}
	r.snapshot.Attempts = append(r.snapshot.Attempts, dispatch.WorkflowAttempt{ID: formerAgentOtherAttempt, TaskKey: "docs", TeamRun: r.team, Current: true,
		Definition: dispatch.WorkflowTask{ID: "docs", Role: "implementer", Agent: "alpha"}, Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: &stopReplacementPlacement}}})
	r.snapshot.Tasks = append(r.snapshot.Tasks, dispatch.WorkflowTaskSlot{Key: "docs", TeamRun: r.team, Attempt: formerAgentOtherAttempt, LaunchReady: true, ReadinessRevision: 6})
	docs, _ := r.startTurn(t, 1)
	if docs.Claim != r.former.Claim {
		t.Fatalf("the other task went to %s, want the former agent %s", docs.Claim, r.former.Claim)
	}
	return docs
}

// run reads the issue once, as each of the daemon's reads does.
func (r *formerAgentRig) run(t *testing.T, task int) error {
	t.Helper()
	if err := r.w.settleTaskDeliveries(t.Context(), r.snapshot); err != nil {
		t.Fatal(err)
	}
	slot := r.snapshot.Tasks[task]
	attempt, _ := taskAttemptOf(r.snapshot, slot.Attempt)
	return r.w.runSelectedTask(t.Context(), r.client, r.snapshot, slot, attempt)
}

// runAndWait reads the issue while the former agent does not end. The read settles what brought it, or
// each notification of the issue would come back every second, and another read is owed.
func (r *formerAgentRig) runAndWait(t *testing.T, why string) {
	t.Helper()
	if err := r.run(t, 0); err != nil {
		t.Errorf("%s: the read of the issue is not settled: %v", why, err)
	}
	if !r.w.taskIssues.owesRetry() {
		t.Errorf("%s: the daemon owes no further read of the issue, so it does not ask again", why)
	}
}

// calls is the place of the former agent's stop and of the next agent's start among the calls of the
// runtime, and -1 for the one that did not happen.
func (r *formerAgentRig) calls() (stop, start int) {
	calls := r.rt.Calls()
	stop = slices.IndexFunc(calls, func(c fake.Call) bool { return c.Method == "Stop" && c.Locator.Claim == r.former.Claim })
	start = slices.IndexFunc(calls, func(c fake.Call) bool { return c.Method == "Spawn" && c.Spec.Claim != r.former.Claim })
	return stop, start
}

func (r *formerAgentRig) wantHeld(t *testing.T, why string) {
	t.Helper()
	if stop, start := r.calls(); stop >= 0 || start >= 0 {
		t.Fatalf("%s: the former agent's stop is call %d and the next agent's start is call %d, want neither", why, stop, start)
	}
	if !r.w.taskIssues.owesRetry() {
		t.Fatalf("%s: the daemon owes no further read of the issue, so nothing starts the next agent later", why)
	}
}

func (r *formerAgentRig) wantStoppedFirst(t *testing.T) {
	t.Helper()
	stop, start := r.calls()
	if stop < 0 || start < 0 || stop > start {
		t.Fatalf("the former agent's stop is call %d and the next agent's start is call %d, want the stop first", stop, start)
	}
	saved, _, err := r.st.LatestTaskLaunch(t.Context(), custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || saved.EndedAt == nil {
		t.Fatalf("the former agent's launch has no recorded end: %+v, %v", saved, err)
	}
}

func TestAnotherAgentGetsATaskOnlyAfterItsFormerAgentHasEnded(t *testing.T) {
	t.Parallel()
	t.Run("the former agent is in its turn", func(t *testing.T) {
		t.Parallel()
		r := newFormerAgentRig(t, "alpha", "beta")
		if err := r.run(t, 0); err != nil {
			t.Fatal(err)
		}
		r.wantStoppedFirst(t)
	})
	t.Run("the former agent's turn has ended", func(t *testing.T) {
		t.Parallel()
		r := newFormerAgentRig(t, "alpha", "beta")
		r.endTurn(t, r.former)
		if err := r.run(t, 0); err != nil {
			t.Fatal(err)
		}
		r.wantStoppedFirst(t)
	})
	t.Run("the end is not confirmed", func(t *testing.T) {
		t.Parallel()
		r := newFormerAgentRig(t, "alpha", "beta")
		r.rt.FailStop(errors.New("the process still runs"))
		r.runAndWait(t, "the first try")
		if _, start := r.calls(); start >= 0 {
			t.Fatalf("the next agent started at call %d, and the former agent still runs", start)
		}
	})
	t.Run("the launcher's connection drops while the former agent is stopped", func(t *testing.T) {
		t.Parallel()
		r := newFormerAgentRig(t, "alpha", "beta")
		r.rt.FailStop(errors.New("launcher connection closed before its answer"))
		r.runAndWait(t, "the first try")
		if stop, start := r.calls(); stop < 0 || start >= 0 {
			t.Fatalf("the former agent's stop is call %d and the next agent's start is call %d, want only the stop", stop, start)
		}
		saved, _, err := r.st.LatestTaskLaunch(t.Context(), custodyTestIssue, "build", custodyTestAttempt)
		if err != nil || saved.EndedAt != nil {
			t.Fatalf("a stop with no answer is recorded as the end of the former agent: %+v, %v", saved, err)
		}

		r.rt.FailStop(nil)
		if err := r.run(t, 0); err != nil {
			t.Fatal(err)
		}
		r.wantStoppedFirst(t)
	})
	for name, runs := range map[string]*taskway.Registry{
		"the former agent works on another task":                     nil,
		"the former agent works on another task and has no delivery": taskway.NewRegistry(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := formerAgentRigWith(t, "alpha", "beta", runs)
			docs := r.giveOther(t)
			if err := r.run(t, 0); err != nil {
				t.Fatal(err)
			}
			r.wantHeld(t, "in the turn of the other task")

			r.report(&r.snapshot.Attempts[2], docs)
			if err := r.run(t, 0); err != nil {
				t.Fatal(err)
			}
			r.wantHeld(t, "after its report on the other task, in the same turn")

			r.endTurn(t, docs)
			if err := r.run(t, 0); err != nil {
				t.Fatal(err)
			}
			r.wantStoppedFirst(t)
		})
	}
	for _, state := range []supervise.ClaimState{supervise.StateFailed, supervise.StateQueued} {
		t.Run("the former agent has another task and no process, and is "+string(state), func(t *testing.T) {
			t.Parallel()
			r := newFormerAgentRig(t, "alpha", "beta")
			docs := r.giveOther(t)
			dead := r.machine.Claim()
			dead.State, dead.Locator, dead.Pending = state, nil, nil
			r.restart(r.st, r.w, dead)
			r.rt.ScriptProbeOf(dead.Token, fake.ProbeResult{Kind: runtime.Gone})
			if err := r.run(t, 0); err != nil {
				t.Fatal(err)
			}
			if stop, start := r.calls(); stop >= 0 || start < 0 {
				t.Errorf("the former agent's stop is call %d and the next agent's start is call %d, want only the start", stop, start)
			}
			saved, _, err := r.st.LatestTaskLaunch(t.Context(), custodyTestIssue, "docs", docs.Attempt)
			if err != nil || saved.EndedAt != nil {
				t.Errorf("the former agent's other task lost its launch: %+v, %v", saved, err)
			}
		})
	}
	t.Run("the former agent has no delivery, and an earlier task whose work stands", func(t *testing.T) {
		t.Parallel()
		r := formerAgentRigWith(t, "alpha", "beta", taskway.NewRegistry())
		r.snapshot.Attempts = r.snapshot.Attempts[:1]
		r.snapshot.Attempts[0].Current, r.snapshot.Tasks[0].Attempt = true, custodyTestAttempt
		docs := r.giveOther(t)
		r.snapshot.Attempts[1].Current, r.snapshot.Tasks[1].Attempt = false, formerAgentNextAttempt
		r.snapshot.Attempts = append(r.snapshot.Attempts, dispatch.WorkflowAttempt{ID: formerAgentNextAttempt, TaskKey: "docs", TeamRun: r.team, Current: true,
			Previous: formerAgentOtherAttempt, Definition: dispatch.WorkflowTask{ID: "docs", Role: "implementer", Agent: "beta"}})
		if err := r.run(t, 1); err != nil {
			t.Fatal(err)
		}
		if stop, start := r.calls(); stop < 0 || start < stop {
			t.Fatalf("in the turn of the task that goes to another agent: the former agent's stop is call %d and the next agent's start is call %d, want the stop first", stop, start)
		}
		saved, _, err := r.st.LatestTaskLaunch(t.Context(), custodyTestIssue, "docs", docs.Attempt)
		if err != nil || saved.EndedAt == nil {
			t.Fatalf("the former agent's launch has no recorded end: %+v, %v", saved, err)
		}
	})
	t.Run("the former agent is the architect", func(t *testing.T) {
		t.Parallel()
		r := newFormerAgentRig(t, "owner", "beta")
		if slot, _ := r.former.Claim.Slot(); claim.Role(slot) != claim.RoleArchitect {
			t.Fatalf("the task of the owner went to %s, want the architect", r.former.Claim)
		}
		if err := r.run(t, 0); err != nil {
			t.Fatal(err)
		}
		r.wantHeld(t, "in the architect's turn on the task")

		r.endTurn(t, r.former)
		if err := r.run(t, 0); err != nil {
			t.Fatal(err)
		}
		if stop, start := r.calls(); stop >= 0 || start < 0 {
			t.Fatalf("after its turn the architect's stop is call %d and the next agent's start is call %d, want only the start", stop, start)
		}
	})
}

// leftByAFailedStart is a runtime under tmux whose failed start left a launcher: no start gave its
// locator, and the search finds it for as long as it runs.
type leftByAFailedStart struct {
	*fake.Runtime
	runs atomic.Bool
}

func (r *leftByAFailedStart) FindTaskProcess(_ context.Context, worker claim.Token, generation uint64) (runtime.Locator, bool, error) {
	return runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: worker, Incarnation: "4711:42",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1", Generation: generation}}, r.runs.Load(), nil
}

func TestAnotherAgentWaitsForWhatAFailedStartOfTheFormerAgentLeft(t *testing.T) {
	t.Parallel()
	r := formerAgentIssue(t, "alpha", nil)
	left := &leftByAFailedStart{Runtime: r.rt}
	left.runs.Store(true)
	r.sup.deps.Runtime = left
	r.rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("the skill installer failed")})
	if err := r.run(t, 0); err != nil {
		t.Logf("the read whose start fails: %v", err)
	}
	launch, found, err := r.st.LatestTaskLaunch(t.Context(), custodyTestIssue, "build", custodyTestAttempt)
	machine, exists := r.sup.Machine(launch.Claim)
	if err != nil || !found || !exists {
		t.Fatalf("the failed start left the launch %+v (%t) and a worker: %t, %v", launch, found, exists, err)
	}
	testwait.Returns(t, "the failed start", machine.Wait)
	if c := machine.View().Claim; c.Locator != nil {
		t.Fatalf("the start did not fail: the claim holds %+v", c.Locator)
	}
	r.former, r.machine = launch, machine
	r.giveNext("alpha", "beta")

	r.rt.FailStop(errors.New("the launcher still runs"))
	for range 2 {
		r.runAndWait(t, "the launcher still runs")
		if _, start := r.calls(); start >= 0 {
			t.Fatalf("the next agent started at call %d, and the launcher of the failed start still runs", start)
		}
	}

	left.runs.Store(false)
	r.rt.FailStop(nil)
	if err := r.run(t, 0); err != nil {
		t.Fatal(err)
	}
	if _, start := r.calls(); start < 0 {
		t.Error("nothing of the failed start is left, and the next agent did not start")
	}
}

func TestATaskThatStaysWithItsAgentStopsNothing(t *testing.T) {
	t.Parallel()
	r := newFormerAgentRig(t, "alpha", "alpha")
	r.endTurn(t, r.former)
	for range 2 {
		if err := r.run(t, 0); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Returns(t, "the next delivery", r.machine.Wait)
	if stop, start := r.calls(); stop >= 0 || start >= 0 || len(r.conn.Prompts()) != 2 {
		t.Fatalf("the agent got %d prompts, its stop is call %d and another agent's start is call %d, want 2 prompts and neither",
			len(r.conn.Prompts()), stop, start)
	}
}

func TestAPersonsWordForTheEndOfAFormerAgentIsTaken(t *testing.T) {
	t.Parallel()
	r := newFormerAgentRig(t, "alpha", "beta")
	r.snapshot.Attempts[0].Launches[0].Retired = true
	r.rt.FailStop(errors.New("the machine of the process is gone"))
	if err := r.run(t, 0); err != nil {
		t.Fatal(err)
	}
	if _, start := r.calls(); start < 0 {
		t.Fatal("the next agent did not start after a person said that the former one has ended")
	}
}

// TestATaskThatWasRemovedAndAddedAgainStillWaitsForItsFormerAgent has a launch that Dispatch retired
// when the task came back. Dispatch knew the end of the program alone, and no person has said more.
func TestATaskThatWasRemovedAndAddedAgainStillWaitsForItsFormerAgent(t *testing.T) {
	t.Parallel()
	r := newFormerAgentRig(t, "alpha", "beta")
	ended := time.Now()
	r.snapshot.Attempts[0].Launches[0].Retired, r.snapshot.Attempts[0].Launches[0].EndedAt = true, &ended
	r.rt.FailStop(errors.New("the process still runs"))
	r.runAndWait(t, "the former agent still runs")
	if _, start := r.calls(); start >= 0 {
		t.Fatalf("the next agent started at call %d, and the former agent still runs", start)
	}
	r.rt.FailStop(nil)
	if err := r.run(t, 0); err != nil {
		t.Fatal(err)
	}
	r.wantStoppedFirst(t)
}

func TestTheArchitectHearsOnceOfAFormerAgentThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	r := newFormerAgentRig(t, "alpha", "beta")
	now := time.Now()
	r.w.now = func() time.Time { return now }
	wait := func(why string, d time.Duration, told int) {
		t.Helper()
		now = now.Add(d)
		r.runAndWait(t, why)
		heard := noticesOfKind(t, r.st.Pool(), custodyTestIssue, "message-refused")
		if len(heard) != told {
			t.Fatalf("%s: the architect has %d notices, want %d: %+v", why, len(heard), told, heard)
		}
		for _, name := range []string{"build", custodyTestIssue, "alpha", "the process still runs"} {
			if told > 0 && (heard[0].Role != claim.RoleArchitect || !strings.Contains(heard[0].Reason, name)) {
				t.Errorf("%s: the %s hears %q, want the architect to hear of %q", why, heard[0].Role, heard[0].Reason, name)
			}
		}
	}
	r.rt.FailStop(errors.New("the process still runs"))
	wait("the first try", 0, 0)
	wait("nine minutes later", 9*time.Minute, 0)
	wait("ten minutes after the first try", time.Minute, 1)
	wait("an hour later", time.Hour, 1)

	r.w.formerWaits.Clear()
	wait("the daemon has started again", 0, 1)
	wait("ten minutes after that", 10*time.Minute, 1)

	r.rt.FailStop(nil)
	if err := r.run(t, 0); err != nil {
		t.Fatal(err)
	}
	r.wantStoppedFirst(t)
}

func TestAWaitForAFormerAgentStartsAnewAfterTheTaskWasItsOwnAgain(t *testing.T) {
	t.Parallel()
	r := newFormerAgentRig(t, "alpha", "beta")
	now := time.Now()
	r.w.now = func() time.Time { return now }
	r.rt.FailStop(errors.New("the process still runs"))
	r.runAndWait(t, "the first wait")
	if free, err := r.w.endFormerTaskAgents(t.Context(), r.snapshot, r.former.Task, r.former.Claim); !free || err != nil {
		t.Fatalf("the agent asks for its own task again and gets %t, %v, want the task", free, err)
	}
	now = now.Add(time.Hour)
	r.runAndWait(t, "the second wait")
	if heard := noticesOfKind(t, r.st.Pool(), custodyTestIssue, "message-refused"); len(heard) != 0 {
		t.Errorf("at the first try of the second wait the architect has the notices %+v, want none for ten minutes", heard)
	}
}

// Notifications of an issue come while its task waits, and each has the issue read. Beside them the
// daemon reads it by itself every few seconds, not once more for each of them.
func TestAnIssueWhoseTaskWaitsForAFormerAgentIsReadEveryFewSeconds(t *testing.T) {
	t.Parallel()
	r := newFormerAgentRig(t, "alpha", "beta")
	r.rt.FailStop(errors.New("the process still runs"))
	last := time.Now()
	for range 3 {
		r.runAndWait(t, "a notification")
		time.Sleep(time.Second)
	}
	for n := range 3 {
		if issue := testwait.Receive(t, "the daemon's own read of the issue", r.reads.read); issue != custodyTestIssue {
			t.Fatalf("the daemon read %s, want %s", issue, custodyTestIssue)
		}
		if after := time.Since(last); after < 3*time.Second || after > 15*time.Second {
			t.Errorf("the daemon's own read %d came %s after the one before, want some seconds", n+1, after)
		}
		last = time.Now()
		r.runAndWait(t, "the daemon's own read")
	}
}

func TestAWaitForAFormerAgentIsCountedFromItsOwnStart(t *testing.T) {
	t.Parallel()
	r := newFormerAgentRig(t, "alpha", "beta")
	now := time.Now()
	r.w.now = func() time.Time { return now }
	r.w.formerWaits.Store(r.former.TaskLaunch, now.Add(-time.Hour))
	if err := r.run(t, 0); err != nil {
		t.Fatal(err)
	}
	r.wantStoppedFirst(t)
	if since, waits := r.w.formerWaits.Load(r.former.TaskLaunch); waits {
		t.Errorf("the former agent has ended, and its wait since %v still counts", since)
	}
}
