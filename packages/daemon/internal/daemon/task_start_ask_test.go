package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// rosterAsks stands in for the task issue queue that the daemon's Deps.TaskStartDue (workflowRuntime.taskStartDue)
// offers a read of the claim's issue to, whose reconcile runs the task roster pass (readyWorkerRig.rosterPass). It
// passes each ask to the daemon's taskStartDue, which has no queue here, and records it; answer runs one roster pass
// for each, after the machine's decision has returned, as the queue's read runs on its own goroutine.
type rosterAsks struct {
	mu       sync.Mutex
	claims   []claim.Token
	answered int
	daemon   *workflowRuntime
	logs     *syncBuffer
}

// newRosterAsksRig starts the native task tester of newTaskReadyWorkerRig, or of newSeededTaskReadyWorkerRig when
// seeded, whose machine asks the roster through rosterAsks and logs to it (log). Each configure changes the
// supervisor's Deps before the tester's machine is made.
func newRosterAsksRig(t *testing.T, seeded bool, configure ...func(*supervise.Deps)) (*readyWorkerRig, *rosterAsks) {
	t.Helper()
	asks := &rosterAsks{logs: &syncBuffer{}}
	configure = append([]func(*supervise.Deps){func(deps *supervise.Deps) {
		deps.TaskStartDue, deps.Log = asks.ask, jsonLogger(asks.logs)
	}}, configure...)
	start := newTaskReadyWorkerRig
	if seeded {
		start = newSeededTaskReadyWorkerRig
	}
	rig := start(t, configure...)
	// The tester's issue is a managed one whose plan Dispatch selected, so the roster's pass over it launches the
	// tester's slot while the issue is open (rosterPass).
	rig.snapshot.Labeled, rig.snapshot.Status = true, "in_progress"
	rig.snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{rig.current().Definition}}
	asks.mu.Lock()
	asks.daemon = rig.tasks
	asks.mu.Unlock()
	return rig, asks
}

// log is the end of the machine's log, for a failure message.
func (a *rosterAsks) log() string {
	lines := strings.Split(strings.TrimSpace(a.logs.String()), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return "the supervisor's log, last lines:\n" + strings.Join(lines, "\n")
}

func (a *rosterAsks) ask(c supervise.Claim) {
	a.mu.Lock()
	a.claims = append(a.claims, c.Token)
	daemon := a.daemon
	a.mu.Unlock()
	if daemon != nil {
		daemon.taskStartDue(c)
	}
}

func (a *rosterAsks) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.claims)
}

// answer runs one roster pass for each ask it has not answered yet, and returns how many passes it ran.
func (a *rosterAsks) answer(rig *readyWorkerRig, stage string) int {
	rig.t.Helper()
	ran := 0
	for {
		a.mu.Lock()
		if a.answered >= len(a.claims) {
			a.mu.Unlock()
			return ran
		}
		token := a.claims[a.answered]
		a.answered++
		a.mu.Unlock()
		if token != rig.token {
			rig.t.Fatalf("%s: the machine asked the roster to start %s, want the tester %s", stage, token, rig.token)
		}
		if ran++; ran > 8 {
			rig.t.Fatalf("%s: the machine asked the roster for a start %d times and is still asking", stage, ran)
		}
		rig.rosterPass(fmt.Sprintf("%s: the roster pass the tester's machine asked for", stage))
	}
}

// rosterPass runs the task roster's pass over the tester's issue as applyTaskSnapshot runs it: it takes the starts
// the tester's machine asked for, settles the task deliveries, launches each slot the task graph's decision over the
// issue's facts launches (taskGraphInputs, taskgraph.Decide, launchSelectedTask), then answers each start it took by
// those slots (answerTaskStarts). The releases that decision makes are Dispatch's to apply, and start nothing.
func (r *readyWorkerRig) rosterPass(stage string) {
	r.t.Helper()
	ctx := context.Background()
	snapshot := r.snapshot
	if len(snapshot.Tasks) == 0 {
		snapshot.Tasks = []dispatch.WorkflowTaskSlot{r.slot}
	}
	starts := r.tasks.takeTaskStartAsks(snapshot.Issue)
	defer r.tasks.keepUnanswered(starts)
	if err := r.tasks.settleTaskDeliveries(ctx, snapshot); err != nil {
		r.t.Fatalf("%s: settle the task deliveries: %v", stage, err)
	}
	team, err := r.st.TaskTeamRun(ctx, snapshot.Issue)
	if err != nil {
		r.t.Fatalf("%s: read the issue's task team: %v", stage, err)
	}
	local, err := r.tasks.readLocalTaskIssueFacts(ctx, snapshot.Issue)
	if err != nil {
		r.t.Fatalf("%s: read the issue's local facts: %v", stage, err)
	}
	facts, slots, _ := taskGraphInputs(snapshot, local, team, time.Now())
	for _, action := range taskgraph.Decide(facts) {
		if action.Kind != taskgraph.Launch {
			continue
		}
		starts.launched = append(starts.launched, slots[action.Task])
		if err := r.tasks.launchSelectedTask(ctx, snapshot, slots[action.Task]); err != nil {
			r.t.Fatalf("%s: launch %s: %v", stage, action.Task, err)
		}
	}
	if err := r.tasks.answerTaskStarts(ctx, snapshot, starts); err != nil {
		r.t.Fatalf("%s: answer the starts the tester's machine asked for: %v", stage, err)
	}
	r.follow()
	if r.machine != nil {
		testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
	}
}

// An operator's retry of a native task worker an operator stopped starts its process again, exactly once
// (INFRA-10393). The task roster owns a task worker's process start (legion #13801), so the retry starts it through
// the roster: launch 1 retires and launch 2 starts. The operator's API answers both forms of the retry: a phase
// worker with a phase to restart gets an outbox start row, and any other claim the machine's retry. The control is
// a stopped worker with no retry: its stop holds, and no roster pass starts it.
func TestARetryOfAStoppedTaskWorkerStartsItsProcessOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		retry func(*testing.T, *readyWorkerRig)
	}{
		{name: "the operator's retry (RequestAskedRetry, as POST /legion/v1/operator/claims/{token}/retry sends with no phase to restart)",
			retry: retryStoppedTaskWorkerAsked},
		{name: "the retry of the worker's restarted phase (its outbox start row: StartedBy, then RequestRetry with the row, then the row's task)",
			retry: retryStoppedTaskWorkerByRow},
		{name: "control: no retry, so the operator's stop holds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			first := rig.latest()
			rig.handle(supervise.RequestStop{Claim: rig.token, By: supervise.AskedByOperator, Asked: true})
			stopped := rig.claim()
			if stopped.State != supervise.StateQueued || !stopped.StopHolds() || stopped.Locator != nil && stopped.ProcessEndedAt().IsZero() {
				t.Fatalf("the premise: after the operator's stop the tester is %s with its stop holding %t and process %+v (ended %+v); "+
					"want it queued, stopped and with no live process", stopped.State, stopped.StopHolds(), stopped.Locator, stopped.ProcessEnded)
			}
			asks.answer(rig, "after the stop")
			rig.rosterPass("a roster pass after the stop")
			before := rig.starts()
			if l := rig.latest(); l.Launch != first.Launch || before != 1 {
				t.Fatalf("the premise: after the stop and a roster pass the latest launch is %d after %d process starts; want launch %d and its one start",
					l.Launch, before, first.Launch)
			}
			if tc.retry == nil {
				asks.answer(rig, "with no retry")
				rig.rosterPass("another roster pass with no retry")
				c := rig.claim()
				if starts, l := rig.starts(), rig.latest(); starts != before || l.Launch != first.Launch || c.State != supervise.StateQueued || !c.StopHolds() {
					t.Fatalf("with no retry the stopped tester made %d process starts, its latest launch is %d, and it is %s with its stop holding %t; "+
						"want no start, launch %d, and the stop holding", starts-before, l.Launch, c.State, c.StopHolds(), first.Launch)
				}
				return
			}
			asked := asks.count()
			tc.retry(t, rig)
			asked = asks.count() - asked
			ran := asks.answer(rig, "after the retry")
			after := rig.latest()
			c := rig.claim()
			t.Logf("after the retry: %d asks of the roster, %d passes; starts %d -> %d; latest launch %d (generation %d, ended %v); claim %s generation %d, stop holds %t, pending %+v",
				asked, ran, before, rig.starts(), after.Launch, after.ProcessGeneration, after.EndedAt, c.State, c.Generation, c.StopHolds(), c.Pending)
			if rig.starts() != before+1 || after.Launch != first.Launch+1 || after.ProcessGeneration <= first.ProcessGeneration {
				t.Fatalf("after the retry the tester's machine asked the roster for its start %d times (%d roster passes ran) and %d processes started; "+
					"the latest launch is %d at process generation %d. Want exactly one process started, on launch %d: the retry of a stopped task worker started no process\n%s",
					asked, ran, rig.starts()-before, after.Launch, after.ProcessGeneration, first.Launch+1, asks.log())
			}
			// Duplicates: the restarted tester boots and takes launch 2's task, and a later roster pass starts nothing more.
			rig.boot()
			rig.retireNotice()
			rig.given(after.Launch)
			rig.rosterPass("a roster pass after the restarted tester took its task")
			asks.answer(rig, "after the restarted tester took its task")
			if starts, l := rig.starts(), rig.latest(); starts != before+1 || l.Launch != after.Launch {
				t.Fatalf("after the restarted tester took launch %d's task, %d processes in all started since the stop and the latest launch is %d; "+
					"want exactly one process and launch %d\n%s", after.Launch, starts-before, l.Launch, after.Launch, asks.log())
			}
		})
	}
}

// retryStoppedTaskWorkerAsked sends the retry the operator's API sends a claim with no phase to restart
// (server.retryStart: PrepareAskedRetry, then machineRetry's RequestAskedRetry).
func retryStoppedTaskWorkerAsked(t *testing.T, rig *readyWorkerRig) {
	t.Helper()
	if _, err := rig.machine.PrepareAskedRetry(context.Background(), supervise.AskedByOperator, false); err != nil {
		t.Fatalf("prepare the operator's retry: %v", err)
	}
	rig.handle(supervise.RequestAskedRetry{Claim: rig.token, By: supervise.AskedByOperator})
}

// retryStoppedTaskWorkerByRow runs the outbox start row the operator's retry of a phase worker writes
// (intake.RestartPhase), as the outbox runs a start row for a queued claim with a session: StartedBy, the retry
// with the row, then the row's task.
func retryStoppedTaskWorkerByRow(t *testing.T, rig *readyWorkerRig) {
	t.Helper()
	const row = 9000
	ctx := context.Background()
	task := supervise.RequestDeliver{Claim: rig.token, Task: "Carry on testing.", ID: fmt.Sprintf("%s%d", outboxDeliveryPrefix, row), Row: row}
	if err := rig.machine.StartedBy(ctx, row, &task); err != nil {
		t.Fatalf("record start row %d: %v", row, err)
	}
	rig.handle(supervise.RequestRetry{Claim: rig.token, Row: row})
	// The row's task waits while the tester holds the task of its launch, which the stop kept; the outbox tries
	// the row again later.
	if err := rig.machine.Handle(ctx, task); err != nil {
		t.Logf("start row %d's task: %v", row, err)
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
}

// A native task worker that holds an operator's task, and whose prompts of it start no turn until the daemon retires
// it, is started again exactly once (INFRA-10393). The operator's task is the machine's work, not a task launch's, and
// the attempt's report is in Dispatch, so no roster pass starts the worker: its own machine must. This is the
// relaunch of TestAClaimRetiredForPromptFailuresInAPodOnAnOlderImageComesBackOnTheDaemonsContract, in one tester:
// there each prompt to the pod on the older image is acknowledged, no turn starts within the wait, and the wait's
// end charges a prompt failure (a provider error charges none). As there, a workflow start seeded the worker's
// claim, bound to its tree's lifecycle epoch, which the retirement's launch check reads; a claim the roster admits
// itself is a task-only process, which that check refuses (TestUnregisteredTaskProcessEndsUnderExactCustodyBeforeConfirmingItsReplacement).
func TestATaskWorkerRetiredForPromptFailuresStartsAgainOnce(t *testing.T) {
	t.Parallel()
	promptRetirementStartsOnce(t, false, false)
}

// A task-only worker, whose claim the roster admitted itself and so is bound to no epoch of its tree's lifecycle, is
// retired the same way when its prompts of an operator's task start no turn, and starts again exactly once
// (INFRA-10393). The tree lifecycle's launch check refuses a task-only process on purpose: exact custody, not that
// check, ends it (TestUnregisteredTaskProcessEndsUnderExactCustodyBeforeConfirmingItsReplacement). So the retirement
// first admits the claim to its tree's lifecycle, as an operator's retry admits it, and the check then reads a bound
// claim. An open tree binds it, and one process starts. The control is a tree whose cleanup is reserved, so it is
// closing: it refuses the admission as it refuses a bound worker's launch check, so the worker is not retired, its
// process is not stopped, no process starts, and the only error logged is the tree's refusal, as for a bound worker.
func TestATaskOnlyWorkerRetiredForPromptFailuresStartsAgainOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		closing bool
	}{
		{name: "its tree is open, so the tree binds it and one process starts"},
		{name: "control: its tree's cleanup is reserved, so the tree refuses it as it refuses a bound worker and nothing starts", closing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			promptRetirementStartsOnce(t, true, tc.closing)
		})
	}
}

// promptRetirementStartsOnce sends the tester of newRosterAsksRig an operator's task, seeded unless taskOnly, whose
// prompts start no turn until the daemon retires it. It wants one retirement that stopped the tester's process, and
// exactly one process started after it, with no error logged from the operator's deliver to that start. When closing,
// the tester's tree's cleanup is reserved before the last turn wait ends, and it wants what the tree's refusal of a
// bound worker's launch check gives: no retirement, no stop and no start, at no tree epoch, with only that refusal
// logged as an error.
func promptRetirementStartsOnce(t *testing.T, taskOnly, closing bool) {
	t.Helper()
	rig, asks := newRosterAsksRig(t, !taskOnly, func(deps *supervise.Deps) { deps.Timeouts.RPC = promptTurnWait })
	rig.workTheLaunch("completed")
	rig.reportTheLaunch()
	if c := rig.claim(); c.Pending != nil || c.Locator == nil || !c.ProcessEndedAt().IsZero() || (c.TreeEpoch == 0) != taskOnly {
		t.Fatalf("the premise: after its reported task the tester holds %+v with process %+v (ended %+v) at tree epoch %d; "+
			"want no task and a live process, at an epoch bound unless the claim is task-only (%t)", c.Pending, c.Locator, c.ProcessEnded, c.TreeEpoch, taskOnly)
	}
	logged := asks.logs.Len()
	rig.handle(supervise.RequestDeliver{Claim: rig.token, Task: "Carry on with the plan.", Reason: "the operator's task"})
	held := rig.claim().Pending
	if held == nil || held.TaskLaunch != nil || held.Relaunch() {
		t.Fatalf("the premise: after the operator's deliver the tester holds %+v, want the operator's task", held)
	}
	before, stops, asked := rig.starts(), len(rig.rt.CallsOf("Stop")), asks.count()
	limit := rig.sup.deps.Limits.PromptFailures
	for failure := 1; failure <= limit; failure++ {
		sentPrompt(t, rig, held.ID, failure)
		if closing && failure == limit {
			reserveTreeCleanup(t, rig)
		}
		passTurnWait(t, rig)
		if failure < limit {
			if got := rig.claim().Budgets.PromptFailures; got != failure {
				t.Fatalf("the premise: after %d turn waits ran out the tester has %d prompt failures, want %d\n%s", failure, got, failure, asks.log())
			}
			// The process is alive, so the machine sends the task again.
			rig.observe(runtime.Alive, false)
		}
	}
	if closing {
		testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return rig.starts() > before })
		ran := asks.answer(rig, "after the refused retirement")
		c, errs := rig.claim(), loggedErrors(asks.logs.String()[logged:])
		refused := len(errs) > 0
		for _, line := range errs {
			refused = refused && strings.Contains(line, treelifecycle.ErrCleanupReserved.Error())
		}
		if rig.starts() != before || c.Budgets.PromptRetires != 0 || len(rig.rt.CallsOf("Stop")) != stops || c.TreeEpoch != 0 || !refused {
			t.Fatalf("in a tree whose cleanup is reserved, after %d prompts that started no turn the tester made %d process starts (%d roster passes ran), "+
				"has %d prompt retirements, its process had %d stops, it is %s at tree epoch %d, and its machine logged the errors below; want no start, "+
				"no retirement and no stop, at no epoch, and only the tree's refusal (%q) logged as an error: the closing tree did not refuse the "+
				"task-only worker's relaunch as it refuses a bound worker's\n%s\n%s", limit, rig.starts()-before, ran, c.Budgets.PromptRetires,
				len(rig.rt.CallsOf("Stop"))-stops, c.State, c.TreeEpoch, treelifecycle.ErrCleanupReserved, strings.Join(errs, "\n"), asks.log())
		}
		return
	}
	retired := rig.claim()
	if retired.Budgets.PromptRetires != 1 || len(rig.rt.CallsOf("Stop")) <= stops {
		what, why := "the premise: ", ""
		if taskOnly {
			what, why = "", ": a task-only worker whose prompts start no turn was never retired"
		}
		t.Fatalf("%safter %d prompts that started no turn the tester has %d prompt failures and %d prompt retirements, is %s, and its process had %d stops; "+
			"want one retirement that stopped its process%s\n%s", what, limit, retired.Budgets.PromptFailures, retired.Budgets.PromptRetires, retired.State,
			len(rig.rt.CallsOf("Stop"))-stops, why, asks.log())
	}
	testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return rig.starts() > before+1 })
	ran := asks.answer(rig, "after the retirement")
	c := rig.claim()
	t.Logf("after the retirement: %d asks of the roster, %d passes; starts %d -> %d; claim %s generation %d at tree epoch %d, process %+v (ended %+v), pending %+v",
		asks.count()-asked, ran, before, rig.starts(), c.State, c.Generation, c.TreeEpoch, c.Locator, c.ProcessEnded, c.Pending)
	if rig.starts() != before+1 {
		t.Fatalf("after its retirement for prompt failures the tester made %d process starts (its machine asked the roster %d times); "+
			"want exactly one: a task worker retired for prompt failures was not started again\n%s", rig.starts()-before, asks.count()-asked, asks.log())
	}
	if errs := loggedErrors(asks.logs.String()[logged:]); len(errs) != 0 {
		t.Fatalf("from the operator's deliver to the restart the tester's machine logged %d errors, want none:\n%s", len(errs), strings.Join(errs, "\n"))
	}
	// Duplicates: the restarted tester is sent the operator's task again, and a later roster pass starts nothing more.
	rig.boot()
	sentPrompt(t, rig, held.ID, limit+1)
	rig.rosterPass("a roster pass after the restarted tester was sent its task")
	asks.answer(rig, "after the restarted tester was sent its task")
	if starts := rig.starts(); starts != before+1 {
		t.Fatalf("after the restarted tester was sent its task, %d processes in all started since the retirement; want exactly one\n%s", starts-before, asks.log())
	}
}

// reserveTreeCleanup reserves the cleanup of the tester's tree, as a workflow close does, so the tree is closing.
func reserveTreeCleanup(t *testing.T, rig *readyWorkerRig) {
	t.Helper()
	if err := store.TransactScoped(context.Background(), rig.pool, "close the tester's tree", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", rig.issue.Tree, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		t.Fatalf("reserve the cleanup of the tester's tree: %v", err)
	}
}

// loggedErrors is each line of a JSON log at level ERROR.
func loggedErrors(log string) []string {
	var errs []string
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, `"level":"ERROR"`) {
			errs = append(errs, line)
		}
	}
	return errs
}

// A native task worker whose attempt's report Dispatch holds, and whose idle process the daemon ended, starts exactly
// once when a start row asks it to run a production check's look (INFRA-10393). The outbox runs that row as it runs
// any start of a queued claim with a session (outbox.go: StartedBy, the retry with the row, then the row's task).
// No slot of the roster serves the worker once its attempt is reported, so the roster pass its machine asks for
// starts nothing, and the machine must start it. The control is the same worker with no start row: it stays down.
func TestAReportedTaskWorkerStartsOnceForAStartRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		row  int64
	}{
		{name: "a production check look's start row", row: 9100},
		{name: "control: no start row, so the ended worker stays down"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			ended := rig.claim()
			if ended.State != supervise.StateQueued || ended.Session == "" || ended.Locator != nil && ended.ProcessEndedAt().IsZero() ||
				ended.StopHolds() || ended.Pending != nil {
				t.Fatalf("the premise: after the end of its idle session the tester is %s in session %q with process %+v (ended %+v), "+
					"its stop holding %t and holding %+v; want it queued with its session, no live process, no stop and no task",
					ended.State, ended.Session, ended.Locator, ended.ProcessEnded, ended.StopHolds(), ended.Pending)
			}
			asks.answer(rig, "after the end")
			rig.rosterPass("a roster pass after the end")
			before, asked := rig.starts(), asks.count()
			if tc.row == 0 {
				asks.answer(rig, "with no start row")
				rig.rosterPass("another roster pass with no start row")
				if starts, c := rig.starts(), rig.claim(); starts != before || c.State != supervise.StateQueued {
					t.Fatalf("with no start row the ended tester made %d process starts and is %s; want no start and the tester queued",
						starts-before, c.State)
				}
				return
			}
			task := runCheckLookStartRow(t, rig, tc.row)
			ran := asks.answer(rig, "after the start row")
			c := rig.claim()
			t.Logf("after the start row: %d asks of the roster, %d passes; starts %d -> %d; claim %s generation %d, process %+v (ended %+v), pending %+v",
				asks.count()-asked, ran, before, rig.starts(), c.State, c.Generation, c.Locator, c.ProcessEnded, c.Pending)
			if rig.starts() != before+1 {
				t.Fatalf("after start row %d the tester made %d process starts (its machine asked the roster %d times, %d roster passes ran); "+
					"want exactly one: a reported task worker's start row started no process\n%s", tc.row, rig.starts()-before, asks.count()-asked, ran, asks.log())
			}
			// Duplicates: the started tester boots and is sent the look's task, and a later roster pass starts nothing more.
			rig.boot()
			sentPrompt(t, rig, task.ID, 1)
			rig.rosterPass("a roster pass after the started tester was sent the look's task")
			asks.answer(rig, "after the started tester was sent the look's task")
			if starts := rig.starts(); starts != before+1 {
				t.Fatalf("after the started tester was sent the look's task, %d processes in all started since the start row; want exactly one\n%s",
					starts-before, asks.log())
			}
		})
	}
}

// runCheckLookStartRow runs the start row of a production check's look for the tester, as the outbox runs a start row
// for a queued claim with a session: StartedBy, the retry with the row, then the row's task.
func runCheckLookStartRow(t *testing.T, rig *readyWorkerRig, row int64) supervise.RequestDeliver {
	t.Helper()
	ctx := context.Background()
	task := supervise.RequestDeliver{Claim: rig.token, Task: "Production check of LEGION-208. Look 2.", ID: fmt.Sprintf("%s%d", outboxDeliveryPrefix, row),
		Row: row, CheckLook: supervise.CheckLook{Look: 2, OpenedAt: time.Now().UTC().Truncate(time.Microsecond)}}
	if err := rig.machine.StartedBy(ctx, row, &task); err != nil {
		t.Fatalf("record start row %d: %v", row, err)
	}
	rig.handle(supervise.RequestRetry{Claim: rig.token, Row: row}, task)
	return task
}

// A reported native task worker whose issue's plan holds a ready slot of its role, with no attempt yet, starts exactly
// once when a start row asks it to run a production check's look, or an operator retries it (INFRA-10393). A done
// issue's roster pass launches no slot of it but its retro's (taskgraph.Decide), so no slot of that pass serves the
// worker. An open issue's pass takes the ready slot in Dispatch, which starts no process; the worker then holds the
// look's task, and the roster's pass starts no worker that holds such a task (runSelectedTask). So in each case the
// worker's machine must start it. The control is a ready slot of another role, which never served the worker.
func TestAReportedTaskWorkerWithAReadySlotOfItsRoleStartsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		done  bool
		role  claim.Role
		retry bool
	}{
		{name: "a look's start row, its issue done, so the roster pass launches no slot", done: true, role: claim.RoleTester},
		{name: "a look's start row, its issue open, so the roster pass takes the ready slot and starts no process", role: claim.RoleTester},
		{name: "an operator's retry with no task, its issue done, so the roster pass launches no slot", done: true, role: claim.RoleTester, retry: true},
		{name: "control: a look's start row, the ready slot of another role", done: true, role: claim.RoleReviewer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			taking := &takingDispatch{readyWorkerDispatch: rig.client}
			rig.tasks.dispatch = taking
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			ended := rig.claim()
			if ended.State != supervise.StateQueued || ended.Session == "" || ended.Locator != nil && ended.ProcessEndedAt().IsZero() ||
				ended.StopHolds() || ended.Pending != nil || rig.current().Report == nil {
				t.Fatalf("the premise: after the end of its idle session the tester is %s in session %q with process %+v (ended %+v), "+
					"its stop holding %t, holding %+v, and its attempt's report is %+v; want it queued with its session, no live process, "+
					"no stop and no task, and its attempt reported", ended.State, ended.Session, ended.Locator, ended.ProcessEnded,
					ended.StopHolds(), ended.Pending, rig.current().Report)
			}
			asks.answer(rig, "after the end")
			rig.snapshot.Tasks = []dispatch.WorkflowTaskSlot{rig.slot, {Key: "test-2", Role: string(tc.role), Ready: true, ReadinessRevision: 7}}
			if tc.done {
				rig.snapshot.Status, rig.snapshot.Open = "done", false
			}
			before, asked := rig.starts(), asks.count()
			const row = 9200
			var task supervise.RequestDeliver
			if tc.retry {
				retryStoppedTaskWorkerAsked(t, rig)
			} else {
				task = runCheckLookStartRow(t, rig, row)
			}
			ran := asks.answer(rig, "after the start")
			c, takes := rig.claim(), taking.taken()
			t.Logf("after the start: %d asks of the roster, %d passes, takes %v; starts %d -> %d; claim %s generation %d, process %+v (ended %+v), pending %+v",
				asks.count()-asked, ran, takes, before, rig.starts(), c.State, c.Generation, c.Locator, c.ProcessEnded, c.Pending)
			if wantTakes := !tc.done; (len(takes) != 0) != wantTakes {
				t.Fatalf("the premise: with its issue %q the roster passes took %v in Dispatch; want a take of the ready slot %t", rig.snapshot.Status, takes, wantTakes)
			}
			if rig.starts() != before+1 {
				t.Fatalf("with its issue %q and a ready slot of the %s role, after %s the tester made %d process starts (its machine asked the roster "+
					"%d times, %d roster passes ran); want exactly one: a slot that started no process was taken to serve the start\n%s",
					rig.snapshot.Status, tc.role, tc.name, rig.starts()-before, asks.count()-asked, ran, asks.log())
			}
			// Duplicates: the started tester boots and is sent the look's task, and a later roster pass starts nothing more.
			// Dispatch now holds the taken slot's attempt, which this rig does not run, so the pass sees only the tester's.
			rig.snapshot.Tasks = rig.snapshot.Tasks[:1]
			rig.boot()
			if !tc.retry {
				sentPrompt(t, rig, task.ID, 1)
			}
			rig.rosterPass("a roster pass after the started tester booted")
			asks.answer(rig, "after the started tester booted")
			if starts := rig.starts(); starts != before+1 {
				t.Fatalf("with its issue %q, %d processes in all started since %s; want exactly one\n%s", rig.snapshot.Status, starts-before, tc.name, asks.log())
			}
		})
	}
}

// takingDispatch is the tester's Dispatch, which also grants each take of a task a new attempt and keeps the takes.
type takingDispatch struct {
	*readyWorkerDispatch
	mu    sync.Mutex
	takes []string
}

func (d *takingDispatch) TakeTask(_ context.Context, _, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.takes = append(d.takes, task)
	return dispatch.TaskGrant{Task: task, Attempt: fmt.Sprintf("%s-attempt-%d", task, len(d.takes)), TeamRun: take.TeamRun}, nil
}

func (d *takingDispatch) taken() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.takes)
}

// sentPrompt waits for the nth prompt of delivery to the tester and returns it.
func sentPrompt(t *testing.T, rig *readyWorkerRig, delivery string, nth int) fake.Prompt {
	t.Helper()
	var sent []fake.Prompt
	testwait.Eventually(t, fmt.Sprintf("prompt %d of delivery %s to be sent", nth, delivery), func() bool {
		sent = sent[:0]
		for _, p := range rig.conn.Prompts() {
			if p.DeliveryID == delivery {
				sent = append(sent, p)
			}
		}
		return len(sent) >= nth
	})
	return sent[nth-1]
}

// promptTurnWait is the wait for the turn of a sent prompt (Timeouts.RPC) in TestATaskWorkerRetiredForPromptFailuresStartsAgainOnce,
// longer than every other wait of the rig, so the wait's timer is the one passTurnWait finds.
const promptTurnWait = 3 * time.Minute

// passTurnWait passes the wait for the turn of the prompt the tester was sent, with no turn started.
func passTurnWait(t *testing.T, rig *readyWorkerRig) {
	t.Helper()
	clock := rig.sup.deps.Clock.(*hourClock)
	var due time.Time
	testwait.Eventually(t, "the wait for the turn of the sent prompt to be armed", func() bool {
		now := clock.Now()
		clock.mu.Lock()
		defer clock.mu.Unlock()
		for _, timer := range clock.timers {
			if !timer.stopped && timer.due.After(now.Add(promptTurnWait-time.Minute)) && timer.due.Before(now.Add(promptTurnWait+time.Second)) {
				due = timer.due
				return true
			}
		}
		return false
	})
	clock.passTheHold(due)
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
}
