package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// rosterAsks stands in for the task issue queue that the daemon's Deps.TaskStartDue (workflowRuntime.taskStartDue)
// offers a read of the claim's issue to, whose reconcile runs the task roster pass (applyTaskSnapshot, passRoster). It
// passes each ask to the daemon's taskStartDue, which has no queue here, and records it; answer runs one roster pass
// for each, after the machine's decision has returned, as the queue's read runs on its own goroutine.
type rosterAsks struct {
	mu       sync.Mutex
	claims   []claim.Token
	answered int
	daemon   *workflowRuntime
	logs     *syncBuffer
	// restored, if not nil, changes the Deps of each supervisor that restoreTester makes, before it restores the
	// tester's machine: the configure functions of newRosterAsksRig change only the first supervisor's.
	restored func(*supervise.Deps)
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

// answer runs one roster pass for each ask it has not answered yet, fails the test if a pass fails, and returns how
// many passes it ran.
func (a *rosterAsks) answer(rig *readyWorkerRig, stage string) int {
	rig.t.Helper()
	ran, errs := a.answerFailing(rig, stage)
	if len(errs) > 0 {
		rig.t.Fatalf("%s: the roster passes the tester's machine asked for: %v", stage, errors.Join(errs...))
	}
	return ran
}

// answerFailing runs one roster pass for each ask it has not answered yet, and returns how many passes it ran and
// the error of each pass that failed.
func (a *rosterAsks) answerFailing(rig *readyWorkerRig, stage string) (int, []error) {
	rig.t.Helper()
	ran := 0
	var errs []error
	for {
		a.mu.Lock()
		if a.answered >= len(a.claims) {
			a.mu.Unlock()
			return ran, errs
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
		if err := rig.passRoster(); err != nil {
			errs = append(errs, err)
		}
	}
}

// rosterPass runs the task roster's pass over the tester's issue (passRoster) and fails the test if the pass fails.
func (r *readyWorkerRig) rosterPass(stage string) {
	r.t.Helper()
	if err := r.passRoster(); err != nil {
		r.t.Fatalf("%s: the roster pass over the tester's issue: %v", stage, err)
	}
}

// passRoster runs the task roster's pass over the tester's issue, the daemon's own (applyTaskSnapshot), on a
// snapshot whose task slots hold the tester's unless the test set others. The pass takes the starts the tester's
// machine asked for and answers them after its task graph decision has run (answerTaskStarts). It returns the pass's
// error once the tester's machine has made the decisions the pass started.
func (r *readyWorkerRig) passRoster() error {
	r.t.Helper()
	snapshot := r.snapshot
	if len(snapshot.Tasks) == 0 {
		snapshot.Tasks = []dispatch.WorkflowTaskSlot{r.slot}
	}
	err := r.tasks.applyTaskSnapshot(context.Background(), snapshot, nil, nil)
	r.follow()
	if r.machine != nil {
		testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
	}
	return err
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
	// No start of the tester comes from outside the test's own calls: the rig runs no reconcile loop and no worker
	// stream (its workflow runtime has no issue queue, so the machine's ask of the roster only records the ask), its
	// clock fires a timer only when the test passes it, and the test feeds the runtime's observations. So once the
	// machine's decisions in flight end, every start so far is counted, and only the roster's pass below (answer) can
	// make another. The test waits for that end, not for a fixed span.
	if closing {
		testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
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
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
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
// once when a start row wakes it for a message to its role (INFRA-10393). The outbox runs that row as it runs
// any start of a queued claim with a session (outbox.go: StartedBy, the retry with the row, then the row's task).
// No slot of the roster serves the worker once its attempt is reported, so the roster pass its machine asks for
// starts nothing, and the machine must start it. The control is the same worker with no start row: it stays down.
func TestAReportedTaskWorkerStartsOnceForAStartRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		row  int64
	}{
		{name: "a role message wake's start row", row: 9100},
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
			task := runWakeStartRow(t, rig, tc.row)
			ran := asks.answer(rig, "after the start row")
			c := rig.claim()
			t.Logf("after the start row: %d asks of the roster, %d passes; starts %d -> %d; claim %s generation %d, process %+v (ended %+v), pending %+v",
				asks.count()-asked, ran, before, rig.starts(), c.State, c.Generation, c.Locator, c.ProcessEnded, c.Pending)
			if rig.starts() != before+1 {
				t.Fatalf("after start row %d the tester made %d process starts (its machine asked the roster %d times, %d roster passes ran); "+
					"want exactly one: a reported task worker's start row started no process\n%s", tc.row, rig.starts()-before, asks.count()-asked, ran, asks.log())
			}
			// Duplicates: the started tester boots and is sent the wake's task, and a later roster pass starts nothing more.
			rig.boot()
			sentPrompt(t, rig, task.ID, 1)
			rig.rosterPass("a roster pass after the started tester was sent the wake's task")
			asks.answer(rig, "after the started tester was sent the wake's task")
			if starts := rig.starts(); starts != before+1 {
				t.Fatalf("after the started tester was sent the wake's task, %d processes in all started since the start row; want exactly one\n%s",
					starts-before, asks.log())
			}
		})
	}
}

// runWakeStartRow runs the start row that wakes the tester for a message to its role, as the outbox runs a start row
// for a queued claim with a session: StartedBy, the retry with the row, then the row's task.
func runWakeStartRow(t *testing.T, rig *readyWorkerRig, row int64) supervise.RequestDeliver {
	t.Helper()
	task := wakeTask(rig, row)
	if err := rig.machine.StartedBy(context.Background(), row, &task); err != nil {
		t.Fatalf("record start row %d: %v", row, err)
	}
	rig.handle(supervise.RequestRetry{Claim: rig.token, Row: row}, task)
	return task
}

// wakeTask is the task of the start row that wakes the tester for a message to its role (pods.WakeRoleMessage), as
// the outbox gives it: the row's task, with the wake as its reason. A production check's look, which these tests once
// used, no longer acts (record.LookHolds), so its start row starts nothing; a wake still does.
func wakeTask(rig *readyWorkerRig, row int64) supervise.RequestDeliver {
	return supervise.RequestDeliver{Claim: rig.token, Task: "A message to the tester of LEGION-208 waits. Read it and answer it.",
		ID: fmt.Sprintf("%s%d", outboxDeliveryPrefix, row), Row: row, Reason: wakeReason(pods.WakeRoleMessage, "")}
}

// A reported native task worker whose launches failed until its claim ended, and which holds no task, starts
// exactly once when a start row wakes it for a message to its role (INFRA-10393). Its claim ends exhausted when its
// launch failures ran out, and failed when a launch was refused without a charge (a system prompt too large, say).
// The outbox runs that row for either claim as a retry with the row, then gives it the row's task (outbox.go). The retry clears the claim's end, and the start it asks of the
// roster must then start the worker: no slot of the roster serves a reported worker, so its machine starts it. The
// control is the exhausted worker with no start row: it stays exhausted, and nothing starts it.
func TestAFailedReportedTaskWorkerStartsOnceForAStartRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
		row   int64
	}{
		{name: "an exhausted tester: a role message wake's start row", state: supervise.StateExhausted, row: 9300},
		{name: "a failed tester: a role message wake's start row", state: supervise.StateFailed, row: 9300},
		{name: "control: no start row, so the exhausted tester stays down", state: supervise.StateExhausted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			restoreFailedTester(t, rig, asks, tc.state)
			if c := rig.claim(); c.State != tc.state || c.Session == "" || c.Locator != nil || c.Pending != nil || c.StopHolds() {
				t.Fatalf("the premise: the restored tester is %s in session %q with process %+v, holding %+v, its stop holding %t; "+
					"want it %s with its session, no process, no task and no stop", c.State, c.Session, c.Locator, c.Pending, c.StopHolds(), tc.state)
			}
			rig.rosterPass("a roster pass over the ended tester")
			before, asked := rig.starts(), asks.count()
			if tc.row == 0 {
				asks.answer(rig, "with no start row")
				rig.rosterPass("another roster pass with no start row")
				if starts, c := rig.starts(), rig.claim(); starts != before || c.State != tc.state {
					t.Fatalf("with no start row the %s tester made %d process starts and is %s; want no start and the tester %s",
						tc.state, starts-before, c.State, tc.state)
				}
				return
			}
			task, delivered := runFailedWakeStartRow(t, rig, tc.row)
			ran := asks.answer(rig, "after the start row")
			c := rig.claim()
			t.Logf("after the start row: %d asks of the roster, %d passes; starts %d -> %d; claim %s generation %d, budgets %+v, process %+v, pending %+v; the task's delivery: %v",
				asks.count()-asked, ran, before, rig.starts(), c.State, c.Generation, c.Budgets, c.Locator, c.Pending, delivered)
			if rig.starts() != before+1 || delivered != nil {
				t.Fatalf("after start row %d the %s tester made %d process starts (its machine asked the roster %d times, %d roster passes ran) "+
					"and is %s, and the delivery of the wake's task returned %v; want exactly one start and the task delivered: "+
					"an ended reported task worker's start row started no process\n%s",
					tc.row, tc.state, rig.starts()-before, asks.count()-asked, ran, c.State, delivered, asks.log())
			}
			// Duplicates: the started tester boots and is sent the wake's task, and a later roster pass starts nothing more.
			rig.boot()
			sentPrompt(t, rig, task.ID, 1)
			rig.rosterPass("a roster pass after the started tester was sent the wake's task")
			asks.answer(rig, "after the started tester was sent the wake's task")
			if starts := rig.starts(); starts != before+1 {
				t.Fatalf("after the started tester was sent the wake's task, %d processes in all started since the start row; want exactly one\n%s",
					starts-before, asks.log())
			}
		})
	}
}

// runFailedWakeStartRow runs the start row that wakes the ended tester for a message to its role, as the outbox runs a
// start row for a failed or exhausted claim: StartedBy, the retry with the row (with all its budgets, since only a
// production check's look kept one attempt left), then the row's task. It returns the task and the error of its
// delivery, which an ended claim refuses.
func runFailedWakeStartRow(t *testing.T, rig *readyWorkerRig, row int64) (supervise.RequestDeliver, error) {
	t.Helper()
	ctx := context.Background()
	task := wakeTask(rig, row)
	if err := rig.machine.StartedBy(ctx, row, &task); err != nil {
		t.Fatalf("record start row %d: %v", row, err)
	}
	rig.handle(supervise.RequestRetry{Claim: rig.token, Row: row})
	err := rig.machine.Handle(ctx, task)
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	return task, err
}

// restoreFailedTester stops the tester's supervisor and records the tester's claim as ended in state, with no
// process, as a daemon whose launches of it failed leaves it (supervise.Machine.exhaust and fail): an exhausted claim
// has its launch failures spent, and a failed claim was refused a launch that charged none. It then restores the
// tester's machine from that record in a new supervisor, which asks the roster through asks and logs to it, as a
// daemon start restores it.
func restoreFailedTester(t *testing.T, rig *readyWorkerRig, asks *rosterAsks, state supervise.ClaimState) {
	t.Helper()
	limit := rig.sup.deps.Limits.LaunchFailures
	restoreTester(t, rig, asks, func(ended *supervise.Claim) {
		ended.State, ended.FailureCause = state, supervise.CauseLaunchRefused
		ended.Failure, ended.Budgets.LaunchFailures = "launch failures ran out", limit
		if state == supervise.StateFailed {
			ended.Failure, ended.Budgets.LaunchFailures = "launch refused, charged no launch failure: the system prompt is too large", 0
		}
		ended.FailedAt = time.Now().UTC().Truncate(time.Microsecond)
		ended.Locator, ended.ProcessEnded, ended.DeathCharged = nil, supervise.EndedProcess{}, false
	})
}

// restartTester restarts the daemon of the tester: it stops the tester's supervisor and restores the tester's machine
// from its stored claim in a new supervisor (restoreTester). The new daemon holds no ask of the old one: the asks the
// task issue queue had not read yet (asks) and the asks the old daemon kept for its next roster pass (taskStartAsks)
// end with it.
func restartTester(t *testing.T, rig *readyWorkerRig, asks *rosterAsks) {
	t.Helper()
	restoreTester(t, rig, asks, nil)
	rig.tasks.taskStartAsks.take(rig.issue.Key)
	asks.mu.Lock()
	asks.answered = len(asks.claims)
	asks.mu.Unlock()
}

// restoreTester stops the tester's supervisor, records the tester's stored claim as change changes it (if change is
// not nil), and restores the tester's machine from that record in a new supervisor, which asks the roster through asks
// and logs to it, as a daemon start restores it.
func restoreTester(t *testing.T, rig *readyWorkerRig, asks *rosterAsks, change func(*supervise.Claim)) {
	t.Helper()
	ctx := context.Background()
	rig.sup.stop()
	stored, found, err := rig.st.ReadClaim(ctx, rig.token)
	if err != nil || !found {
		t.Fatalf("read the tester's claim: found %t, error %v", found, err)
	}
	if change != nil {
		change(&stored)
		if _, err := rig.st.PutClaim(ctx, stored); err != nil {
			t.Fatalf("record the tester's changed claim: %v", err)
		}
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Runtime = rig.rt
	onTheClaimsStore(sup, rig.st, false)
	sup.deps.ClaimActivity = rig.st.ClaimActivity
	sup.deps.TaskClaim, sup.deps.TaskProcessHeld = rig.st.HasTaskClaim, rig.st.TaskProcessHeld
	sup.deps.StepStands = (&workflowRuntime{pool: rig.pool, records: rig.records}).stepStands
	sup.deps.TaskStartDue, sup.deps.Log = asks.ask, jsonLogger(asks.logs)
	if asks.restored != nil {
		asks.restored(&sup.deps)
	}
	sup.deps.Conns.(*fake.Conns).Register(rig.token, rig.conn)
	sup.OnDurableState((&workflowRuntime{pool: rig.pool, records: rig.records, handlers: []intake.Handler{rig.engine}, log: quietLogger()}).claimDurableState)
	if _, err := sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatalf("restore the tester: %v", err)
	}
	rig.sup, rig.runner.supervisor, rig.tasks.outbox.supervisor = sup, sup, sup
	_, unpin, found, err := sup.MachineOf(ctx, rig.token)
	if err != nil || !found {
		t.Fatalf("load the restored tester: found %t, error %v", found, err)
	}
	t.Cleanup(unpin)
	rig.machine, _ = sup.Machine(rig.token)
}

// A reported native task worker whose start row asked its machine for a start starts exactly once when the store does
// not answer the first launch check of that start (INFRA-10393). The machine makes that start once the roster's pass
// answers that the pass started nothing for the worker (AnswerTaskStart). A worker whose process ended gets no retry
// of its own after a failed launch check (relaunchRefused), and the outbox has closed the row, so the start must wait
// for the next pass over the issue, which starts the worker. The control is a launch check that answers: the first
// pass starts the worker.
func TestAReportedTaskWorkerStartsOnceAfterItsLaunchCheckFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refused bool
	}{
		{name: "the store does not answer the first launch check of the start", refused: true},
		{name: "control: the launch check answers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checks := &unansweredLaunchCheck{}
			rig, asks := newRosterAsksRig(t, false, func(deps *supervise.Deps) { checks.Store, deps.Store = deps.Store, checks })
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			rig.rosterPass("a roster pass after the end")
			before, asked := rig.starts(), asks.count()
			checks.unanswered.Store(tc.refused)
			const row = 9400
			task := runWakeStartRow(t, rig, row)
			ran, errs := asks.answerFailing(rig, "after the start row")
			first := rig.starts()
			t.Logf("after the start row: %d asks of the roster, %d passes with errors %v; starts %d -> %d", asks.count()-asked, ran, errs, before, first)
			if failed := len(errs) == 1 && strings.Contains(errs[0].Error(), errLaunchCheckUnanswered.Error()); tc.refused &&
				(first != before || !failed || checks.unanswered.Load()) {
				t.Fatalf("the premise: the first pass after start row %d made %d process starts with errors %v, and the unanswered "+
					"launch check was left unused %t; want no start and the pass failed by that check\n%s",
					row, first-before, errs, checks.unanswered.Load(), asks.log())
			}
			if !tc.refused && (first != before+1 || len(errs) != 0) {
				t.Fatalf("with a launch check that answers, the first pass after start row %d made %d process starts with errors %v; "+
					"want exactly one and no error\n%s", row, first-before, errs, asks.log())
			}
			rig.rosterPass("the next roster pass over the issue")
			c := rig.claim()
			if rig.starts() != before+1 {
				t.Fatalf("after start row %d and two roster passes the tester made %d process starts and is %s holding %+v; want exactly one: "+
					"the launch check that failed lost the start the row asked for\n%s", row, rig.starts()-before, c.State, c.Pending, asks.log())
			}
			// Duplicates: the started tester boots and is sent the wake's task, and a later roster pass starts nothing more.
			rig.boot()
			sentPrompt(t, rig, task.ID, 1)
			rig.rosterPass("a roster pass after the started tester was sent the wake's task")
			asks.answer(rig, "after the started tester was sent the wake's task")
			if starts := rig.starts(); starts != before+1 {
				t.Fatalf("after the started tester was sent the wake's task, %d processes in all started since the start row; want exactly one\n%s",
					starts-before, asks.log())
			}
		})
	}
}

var errLaunchCheckUnanswered = errors.New("the store did not answer the launch check")

// unansweredLaunchCheck is the tester's claim store, whose next launch check fails while unanswered is set, as a
// store that does not answer fails it.
type unansweredLaunchCheck struct {
	supervise.Store
	unanswered atomic.Bool
}

func (s *unansweredLaunchCheck) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if s.unanswered.CompareAndSwap(true, false) {
		return fmt.Errorf("check the launch of %s: %w", c.Token, errLaunchCheckUnanswered)
	}
	return s.Store.CheckLaunch(ctx, c)
}

// A reported native task worker whose issue's plan holds a ready slot of its role, with no attempt yet, starts exactly
// once when a start row wakes it for a message to its role (INFRA-10393). The roster's pass that answers the
// row's ask starts no process for the worker: a done issue's pass launches no slot of it but its retro's
// (taskgraph.Decide), and an open issue's pass takes the ready slot in Dispatch, which starts no process. So the
// worker's machine must start it, whether the pass answers before or after the outbox gives the worker the row's
// task, and also when the row gives it no task, as a by-command worker's start row (outbox.go). The start is made at
// the pass that answers the ask: a pass that counts its take of a ready slot of the worker's role as its start of the
// worker (noteTaskProcessStart) leaves the start to a later pass. Each case also holds with no ready slot. The control
// is a ready slot of another role on an open issue, which never served the worker.
func TestAReportedTaskWorkerWithAReadySlotOfItsRoleStartsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		done  bool
		role  claim.Role
		order startRowOrder
	}{
		{name: "its issue done, the pass answers after the row's task", done: true, role: claim.RoleTester},
		{name: "its issue open, the pass answers after the row's task", role: claim.RoleTester},
		{name: "its issue done, the pass answers between the row's retry and its task", done: true, role: claim.RoleTester, order: answerBeforeTask},
		{name: "its issue open, the pass answers between the row's retry and its task", role: claim.RoleTester, order: answerBeforeTask},
		{name: "its issue done, no ready slot, the pass answers between the row's retry and its task", done: true, order: answerBeforeTask},
		{name: "its issue open, no ready slot, the pass answers between the row's retry and its task", order: answerBeforeTask},
		{name: "its issue open, the row gives the worker no task", role: claim.RoleTester, order: noRowTask},
		{name: "control: its issue open, a ready slot of another role, the pass answers between the row's retry and its task",
			role: claim.RoleReviewer, order: answerBeforeTask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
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
			rig.snapshot.Tasks = []dispatch.WorkflowTaskSlot{rig.slot}
			if tc.role != "" {
				rig.snapshot.Tasks = append(rig.snapshot.Tasks, dispatch.WorkflowTaskSlot{Key: "test-2", Role: string(tc.role), Ready: true, ReadinessRevision: 7})
			}
			if tc.done {
				// Dispatch closed the tester's own slot when its issue was done, so each roster pass only ends the
				// slot's grant in the daemon (releaseTaskGrant).
				closed := time.Now().UTC()
				rig.snapshot.Status, rig.snapshot.Open = "done", false
				rig.snapshot.Tasks[0].ClosedAt = &closed
			}
			before, asked := rig.starts(), asks.count()
			// startedAtTheAnswer fails the test unless the tester made exactly one process start by the end of the
			// roster's pass that answered the row's ask.
			startedAtTheAnswer := func(stage string, ran int) {
				t.Helper()
				if got := rig.starts() - before; got != 1 {
					t.Fatalf("with its issue %q and a ready slot of the %q role, the pass that answered the row's ask %s (%d passes) took %v in Dispatch, "+
						"and by then the tester made %d process starts; want exactly one, made at that pass: a take of a ready slot of the worker's role "+
						"was counted as the pass's start of the worker\n%s", rig.snapshot.Status, tc.role, stage, ran, taking.taken(), got, asks.log())
				}
			}
			const row = 9200
			var task *supervise.RequestDeliver
			ran := 0
			switch tc.order {
			case taskBeforeAnswer:
				delivered := runWakeStartRow(t, rig, row)
				task = &delivered
				ran = asks.answer(rig, "after the row's task")
				startedAtTheAnswer("after the row's task", ran)
			case answerBeforeTask:
				delivered := wakeTask(rig, row)
				task = &delivered
				if err := rig.machine.StartedBy(ctx, row, task); err != nil {
					t.Fatalf("record start row %d: %v", row, err)
				}
				rig.handle(supervise.RequestRetry{Claim: rig.token, Row: row})
				ran = asks.answer(rig, "after the row's retry, before its task")
				startedAtTheAnswer("after the row's retry, before its task", ran)
				rig.handle(delivered)
				ran += asks.answer(rig, "after the row's task")
			case noRowTask:
				if err := rig.machine.StartedBy(ctx, row, nil); err != nil {
					t.Fatalf("record start row %d: %v", row, err)
				}
				rig.handle(supervise.RequestRetry{Claim: rig.token, Row: row})
				ran = asks.answer(rig, "after the row's retry")
				startedAtTheAnswer("after the row's retry", ran)
			}
			c, takes := rig.claim(), taking.taken()
			t.Logf("after the start row: %d asks of the roster, %d passes, takes %v; starts %d -> %d; claim %s generation %d, process %+v (ended %+v), pending %+v",
				asks.count()-asked, ran, takes, before, rig.starts(), c.State, c.Generation, c.Locator, c.ProcessEnded, c.Pending)
			if wantTakes := !tc.done && tc.role != ""; (len(takes) != 0) != wantTakes {
				t.Fatalf("the premise: with its issue %q the roster passes took %v in Dispatch; want a take of the ready slot %t", rig.snapshot.Status, takes, wantTakes)
			}
			// Dispatch now holds the taken slot's attempt, which this rig does not run, so later passes see only the tester's.
			rig.snapshot.Tasks = rig.snapshot.Tasks[:1]
			rig.rosterPass("a later roster pass over the issue")
			asks.answer(rig, "after the later roster pass")
			if rig.starts() != before+1 {
				c = rig.claim()
				t.Fatalf("with its issue %q and a ready slot of the %q role, after %s the tester made %d process starts (its machine asked the roster "+
					"%d times) and is %s holding %+v; want exactly one: a pass that started no process for the tester was taken to serve the start\n%s",
					rig.snapshot.Status, tc.role, tc.name, rig.starts()-before, asks.count()-asked, c.State, c.Pending, asks.log())
			}
			// Duplicates: the started tester boots and is sent the wake's task, and a later roster pass starts nothing more.
			rig.boot()
			if task != nil {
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

// startRowOrder is the order in which the outbox's start row and the roster's answer to the ask of its retry run.
type startRowOrder int

const (
	// taskBeforeAnswer: the outbox gives the worker the row's task before the roster's pass answers.
	taskBeforeAnswer startRowOrder = iota
	// answerBeforeTask: the roster's pass answers between the row's retry and the row's task, as the task issue queue
	// may run the pass on its own goroutine while the outbox runs the row.
	answerBeforeTask
	// noRowTask: the row gives the worker no task, as a by-command worker's start row.
	noRowTask
)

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
	return dispatch.TaskGrant{Task: task, Attempt: uuid.NewString(), TeamRun: take.TeamRun}, nil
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

// A task-only worker that holds an operator's task starts again exactly once when its process dies, and when its
// plugin is stale (INFRA-10393). The roster's pass starts a worker that holds a task of its own only for a role that an
// agent program runs (runSelectedTask), so its machine must start it, as it starts the worker after a prompt retirement
// (TestATaskOnlyWorkerRetiredForPromptFailuresStartsAgainOnce). Each relaunch is checked with the tree's lifecycle,
// which refuses a claim it never bound, so the launch check first admits the claim to that lifecycle. The control is
// a tree whose cleanup is reserved: it refuses the admission as it refuses a bound worker's launch check, and nothing
// starts.
func TestATaskOnlyWorkerThatHoldsAnOperatorsTaskStartsAgainOnce(t *testing.T) {
	t.Parallel()
	died := func(rig *readyWorkerRig) supervise.Event {
		return supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *rig.claim().Locator, Kind: runtime.Gone, At: time.Now()}}
	}
	stale := func(rig *readyWorkerRig) supervise.Event {
		return supervise.StalePlugin{Claim: rig.token, Trigger: "sweep", Credit: rig.sup.deps.RefreshGate.Admit()}
	}
	for _, tc := range []struct {
		name    string
		event   func(rig *readyWorkerRig) supervise.Event
		closing bool
	}{
		{name: "its process dies", event: died},
		{name: "its plugin is stale", event: stale},
		{name: "control: its process dies in a tree whose cleanup is reserved", event: died, closing: true},
		{name: "control: its plugin is stale in a tree whose cleanup is reserved", event: stale, closing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestDeliver{Claim: rig.token, Task: "Carry on with the plan.", Reason: "the operator's task"})
			p := rig.claim().Pending
			if p == nil || p.TaskLaunch != nil || p.Relaunch() {
				t.Fatalf("the premise: after the operator's deliver the tester holds %+v, want the operator's task", p)
			}
			sentPrompt(t, rig, p.ID, 1)
			held := rig.claim()
			if held.TreeEpoch != 0 || held.Locator == nil || !held.ProcessEndedAt().IsZero() || held.State == supervise.StateWorking ||
				held.PluginContract == rig.sup.deps.PluginContract {
				t.Fatalf("the premise: the tester is %s at tree epoch %d with process %+v (ended %+v) on plugin contract %d; "+
					"want it bound to no epoch, out of a turn on a live process, on another contract than the daemon's %d",
					held.State, held.TreeEpoch, held.Locator, held.ProcessEnded, held.PluginContract, rig.sup.deps.PluginContract)
			}
			if tc.closing {
				reserveTreeCleanup(t, rig)
			}
			before, asked := rig.starts(), asks.count()
			err := rig.machine.Handle(context.Background(), tc.event(rig))
			testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
			ran := asks.answer(rig, "after the event")
			c := rig.claim()
			t.Logf("after the event: error %v; %d asks of the roster, %d passes; starts %d -> %d; claim %s generation %d at tree epoch %d, process %+v (ended %+v), pending %+v",
				err, asks.count()-asked, ran, before, rig.starts(), c.State, c.Generation, c.TreeEpoch, c.Locator, c.ProcessEnded, c.Pending)
			if tc.closing {
				if !errors.Is(err, treelifecycle.ErrCleanupReserved) || rig.starts() != before || c.TreeEpoch != 0 {
					t.Fatalf("in a tree whose cleanup is reserved the event returned %v, the tester made %d process starts and is at tree epoch %d; "+
						"want the tree's refusal (%q), no start and no epoch\n%s", err, rig.starts()-before, c.TreeEpoch, treelifecycle.ErrCleanupReserved, asks.log())
				}
				return
			}
			if err != nil || rig.starts() != before+1 || c.TreeEpoch == 0 {
				t.Fatalf("the event returned %v, and the tester made %d process starts (its machine asked the roster %d times, %d roster passes ran) "+
					"and is at tree epoch %d; want no error, exactly one start and a bound epoch: a task-only worker that holds an operator's task "+
					"was not started again\n%s", err, rig.starts()-before, asks.count()-asked, ran, c.TreeEpoch, asks.log())
			}
			// Duplicates: the started tester boots and is sent the operator's task again, and a later roster pass starts nothing more.
			rig.boot()
			sentPrompt(t, rig, p.ID, 2)
			rig.rosterPass("a roster pass after the started tester was sent the operator's task")
			asks.answer(rig, "after the started tester was sent the operator's task")
			if starts := rig.starts(); starts != before+1 {
				t.Fatalf("after the started tester was sent the operator's task, %d processes in all started since the event; want exactly one\n%s",
					starts-before, asks.log())
			}
		})
	}
}

// The operator's retry of a reported task worker whose issue is done answers 202 and starts no process
// (INFRA-10393). The API gives the worker's task back to its reconcile (retryHeldTask), which only wakes the issue. A
// done issue's roster pass launches no slot of the worker, and the worker holds no task of its own, so nothing starts.
// No start is intended there: the worker has no work left. A mutation run that sends the retry to the machine's own
// retry, which asks the roster and starts the worker when the pass starts nothing, fails this test.
func TestTheOperatorsRetryOfAReportedTaskWorkerOnADoneIssueStartsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, asks := newRosterAsksRig(t, false)
	rig.workTheLaunch("completed")
	rig.reportTheLaunch()
	rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
	asks.answer(rig, "after the end")
	// Dispatch closed the tester's own slot when its issue was done.
	closed := time.Now().UTC()
	rig.snapshot.Status, rig.snapshot.Open = "done", false
	rig.snapshot.Tasks = []dispatch.WorkflowTaskSlot{rig.slot}
	rig.snapshot.Tasks[0].ClosedAt = &closed
	rig.rosterPass("a roster pass over the done issue")
	asks.answer(rig, "after the pass over the done issue")
	ended := rig.claim()
	issues, err := rig.st.TaskRetryIssues(ctx, rig.token)
	if ended.State != supervise.StateQueued || ended.Session == "" || ended.Pending != nil || ended.StopHolds() || err != nil ||
		!slices.Equal(issues, []string{rig.issue.Key}) {
		t.Fatalf("the premise: the tester is %s in session %q, holding %+v, its stop holding %t, and its launches stand under %v (%v); "+
			"want it queued with its session, no task and no stop, and its launches under its issue %s",
			ended.State, ended.Session, ended.Pending, ended.StopHolds(), issues, err, rig.issue.Key)
	}
	var woken []string
	operator := api.NewServer("127.0.0.1", 8437, api.Options{
		Supervisor: rig.sup, BootTokens: api.NewBootTokens(rig.st), Project: "legion", DispatchProject: "LEGION",
		OperatorToken: freshSessionOperatorToken, Controller: rig.st, Trees: rig.st, Releaser: rig.rt, Pool: rig.pool, Record: rig.records,
		Handlers: []intake.Handler{rig.engine}, Log: quietLogger(),
		WakeTaskIssue: func(_ context.Context, issue string) error {
			woken = append(woken, issue)
			return nil
		},
		TaskRetryIssues: rig.st.TaskRetryIssues, ReconcilesTaskIssue: func(string) bool { return true },
	}).Handler
	before, asked := rig.starts(), asks.count()

	request := httptest.NewRequest(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.token)+"/retry", nil)
	request.Header.Set("Authorization", "Bearer "+freshSessionOperatorToken)
	response := httptest.NewRecorder()
	operator.ServeHTTP(response, request)
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	if response.Code != http.StatusAccepted || !slices.Equal(woken, []string{rig.issue.Key}) {
		t.Fatalf("the operator's retry answered %d (%s) and woke %v; want 202 and a wake of the tester's issue %s",
			response.Code, strings.TrimSpace(response.Body.String()), woken, rig.issue.Key)
	}
	// The wake reads the issue again: the roster's pass over it.
	rig.rosterPass("the roster pass the retry's wake asks for")
	ran := asks.answer(rig, "after the retry")
	c := rig.claim()
	t.Logf("after the retry: %d asks of the roster, %d passes; starts %d -> %d; claim %s generation %d, process %+v (ended %+v), pending %+v",
		asks.count()-asked, ran, before, rig.starts(), c.State, c.Generation, c.Locator, c.ProcessEnded, c.Pending)
	if rig.starts() != before {
		t.Fatalf("after the operator's retry of the reported tester on its done issue, %d processes started (its machine asked the roster %d times, "+
			"%d roster passes ran); want none: the worker has no work left\n%s", rig.starts()-before, asks.count()-asked, ran, asks.log())
	}
}

// A start that a start row asks of a reported task worker survives a daemon restart between the row's run and the
// roster pass that answers it, and makes exactly one process start (INFRA-10393). The machine keeps the start it
// asked the roster for in its memory (askTaskStart), so a restart drops that ask. The outbox keeps the start row open
// while the ask stands (supervise.Machine.TaskStartWait), so the row runs again after the restart, and its retry
// starts the worker, which holds the row's task. The control is the same row with no restart: the roster's pass
// answers the ask, the machine starts the worker, and the row's next run starts nothing more.
func TestAStartRowsStartOfAReportedTaskWorkerSurvivesADaemonRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
	}{
		{name: "the daemon restarts between the row's run and the roster's answer", restart: true},
		{name: "control: no restart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newRosterAsksRig(t, false)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			rig.handle(supervise.RequestEnd{Claim: rig.token, Reason: "the daemon ends the idle session"})
			asks.answer(rig, "after the end")
			rig.rosterPass("a roster pass after the end")
			before, asked := rig.starts(), asks.count()
			row := enqueueStartRow(t, rig, "Check the release notes of LEGION-208.")
			delivery := fmt.Sprintf("%s%d", outboxDeliveryPrefix, row.ID)
			runStartRow(t, rig, row)
			held := rig.claim()
			if p := held.Pending; p == nil || p.ID != delivery || asks.count() == asked || rig.starts() != before {
				t.Fatalf("the premise: after start row %d ran the tester is %s holding %+v, its machine asked the roster %d times, and it made %d starts; "+
					"want the row's task %s held, a start asked of the roster and none made yet (the row: %s)\n%s",
					row.ID, held.State, p, asks.count()-asked, rig.starts()-before, delivery, startRowState(t, rig, row.ID), asks.log())
			}
			if tc.restart {
				restartTester(t, rig, asks)
			}
			rig.rosterPass("the roster pass after the row")
			ran := asks.answer(rig, "after the roster pass")
			queued := startRowState(t, rig, row.ID)
			if queued != "" {
				runStartRow(t, rig, row)
				ran += asks.answer(rig, "after the row ran again")
			}
			c := rig.claim()
			t.Logf("after the roster pass: the row %q; %d asks of the roster, %d passes; starts %d -> %d; claim %s generation %d, process %+v (ended %+v), pending %+v",
				queued, asks.count()-asked, ran, before, rig.starts(), c.State, c.Generation, c.Locator, c.ProcessEnded, c.Pending)
			if rig.starts() != before+1 {
				t.Fatalf("after start row %d and the roster's pass the tester made %d process starts (its machine asked the roster %d times, %d roster passes ran, "+
					"the row was %q after the pass); want exactly one: the start the row asked for was lost\n%s",
					row.ID, rig.starts()-before, asks.count()-asked, ran, queued, asks.log())
			}
			// Duplicates: the started tester boots and is sent the row's task, a later roster pass starts nothing more, and the
			// row, if it is still open, finishes without another start.
			rig.boot()
			sentPrompt(t, rig, delivery, 1)
			rig.rosterPass("a roster pass after the started tester was sent the row's task")
			asks.answer(rig, "after the started tester was sent the row's task")
			if startRowState(t, rig, row.ID) != "" {
				runStartRow(t, rig, row)
			}
			if starts, left := rig.starts(), startRowState(t, rig, row.ID); starts != before+1 || left != "" {
				t.Fatalf("after the started tester was sent the row's task, %d processes in all started since the row, and the row is %q; "+
					"want exactly one start and the row finished\n%s", starts-before, left, asks.log())
			}
		})
	}
}

// enqueueStartRow queues a start row of the tester that gives it task, as the workflow queues a start of a role.
func enqueueStartRow(t *testing.T, rig *readyWorkerRig, task string) record.OutboxRow {
	t.Helper()
	return enqueueSuperviseRow(t, rig, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: claim.RoleTester, Claim: rig.token,
		Generation: rig.issue.Generation, Task: task})
}

// enqueueSuperviseRow queues a supervise row of the tester's issue, as the workflow queues a start, an end or a close.
func enqueueSuperviseRow(t *testing.T, rig *readyWorkerRig, payload record.SuperviseRequest) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, rig.issue.Key, payload, time.Now())
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row.ID, err = rig.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue the tester's %s row: %v", payload.Op, err)
	}
	return row
}

// runStartRow makes the start row due and runs it as the outbox does (runRow: claim, run, then finish or retry).
func runStartRow(t *testing.T, rig *readyWorkerRig, row record.OutboxRow) {
	t.Helper()
	if err := runOutboxRow(t, rig, row); err != nil {
		t.Fatalf("run start row %d: %v", row.ID, err)
	}
}

// runOutboxRow makes row due and runs it as the outbox does (runRow: claim, run, then finish or retry), and returns the
// error of the run.
func runOutboxRow(t *testing.T, rig *readyWorkerRig, row record.OutboxRow) error {
	t.Helper()
	ctx := context.Background()
	if _, err := rig.pool.Exec(ctx, `update outbox set next_at = now() - interval '1 minute' where id = $1`, row.ID); err != nil {
		t.Fatalf("make outbox row %d due: %v", row.ID, err)
	}
	err := rig.runner.runRow(ctx, row)
	rig.follow()
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	return err
}

// startRowState names the attempts and the last error of start row id, or is empty when the start row is gone. A row
// that the start row's finish queued under its id (queueStartWords: the words of a by-command start) is another row,
// so the start row is gone then too; startWordsOf counts such rows.
func startRowState(t *testing.T, rig *readyWorkerRig, id int64) string {
	t.Helper()
	var kind string
	var attempts int
	var lastError string
	err := rig.pool.QueryRow(context.Background(), `select kind, attempts, last_error from outbox where id = $1`, id).Scan(&kind, &attempts, &lastError)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	if kind != string(record.OutboxKindSupervise) {
		return ""
	}
	return fmt.Sprintf("queued after %d attempts, last error %q", attempts, lastError)
}

// startWordsOf counts the agent message rows of the tester's issue whose payload holds text: the words of a by-command
// start row, which its finish queues (queueStartWords).
func startWordsOf(t *testing.T, rig *readyWorkerRig, text string) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and position($3 in payload::text) > 0`,
		rig.issue.Key, string(record.OutboxKindAgentMessage), text).Scan(&n); err != nil {
		t.Fatalf("count the start words of the tester's issue: %v", err)
	}
	return n
}
