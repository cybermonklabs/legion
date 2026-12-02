package supervise

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func pacedTakeHarness(t *testing.T, rate int, tune ...func(*Deps)) *takeHarness {
	t.Helper()
	pace := pacedDeps(rate)
	h := newTakeHarnessOf(t, queuedClaim(), append([]func(*Deps){pace}, tune...)...)
	h.pace = pace
	return h
}

// The other half of that race, for a task its worker had already taken: a take accepted before a
// launch parks over the process stays the take of that process until the wake's turn, which is
// where the process is let go and so where the take-back is made (replaceNow, runWake). The
// process runs on through the wait, so a turn it starts there is the take's turn: the worker is
// the one that took the task. At the wake's turn the take is taken back, keeping its number and
// its id, and the process the launch starts takes it again under that number, its text decided
// afresh. The claim here is on a plugin that names its task's number (TaskTakeContract), whose
// take only a report naming the number finishes.
//
// The negative control is the take-back made at the park again (replaceNow's interrupted ahead
// of the launch): the task is then taken back while the old process still runs, which this test
// reads at the pending task after the park.
func TestDelayedRelaunchKeepsTheTakeUntilTheWakesTurn(t *testing.T) {
	const task = "implement the plan"
	h := pacedTakeHarness(t, wakeRate, currentPlugin)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: task})
	first := h.wantPrompts(1)[0]

	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	if p := h.pending(); !p.awaitsStart() || p.ID != first.DeliveryID || p.TakenText != task {
		t.Fatalf("the task after the park is %+v, want task %d's take still standing: its process runs until the wake's turn", p, first.Number)
	}
	if stored, ok := h.store.delivery(h.token); !ok || !stored.awaitsStart() {
		t.Fatalf("the stored delivery is %+v (%v), want the take still standing", stored, ok)
	}
	// The session reports that nothing of its own runs, as Oh My Pi's does, so the let-go at the
	// wake's turn ends no work and the task is taken again as it was given (recordEnd).
	h.reportActivity()

	h.advance(waiting.At.Sub(h.clock.Now()))
	h.wantState(StateLaunching)
	if p := h.pending(); p.taken() || p.Number != first.Number || p.ID != first.DeliveryID {
		t.Fatalf("the task after the wake's turn is %+v, want task %d taken back under its id", p, first.Number)
	}
	h.relaunched()

	if again := h.wantPrompts(2)[1]; again.Number != first.Number || again.DeliveryID != first.DeliveryID || again.Message != task {
		t.Fatalf("the take after the relaunch = %+v, want task %d again with its text", again, first.Number)
	}
	answered := h.records.of(answeredLine)
	wantAttr(t, answered[len(answered)-1], "repeat", "false")
}

// A relaunch that same refused take-back abandons leaves no mark. A stale-plugin relaunch marks
// nothing where it is decided: the launch it raises writes PluginRelaunchFor as it starts the
// process that replaces the stale one (markPluginRelaunch, launchNow). The relaunch that cannot
// take the taken task back starts nothing — the process the claim records is kept and no wake is
// raised — so no mark is written at all. A mark there would make the next registration of that
// very process the second stale one in a row and charge it toward failed for a relaunch that
// never ran (staleRegistration); with none, that registration is the first this claim has had
// relaunched, so it is relaunched for free.
//
// The negative control is the mark committed where the relaunch is decided, ahead of its
// take-back: the claim then names this daemon's contract for a relaunch whose take-back the store
// refused, and the re-registration takes the charged path, which this test reads at the mark and
// at the budgets.
func TestATakeBackTheStoreRefusesWhereTheLaunchIsDecidedLeavesNoMarkBehind(t *testing.T) {
	h := pacedTakeHarness(t, wakeRate)
	h.reach(StateReady)

	// The worker takes a task, and the daemon's contract moves after the take, as it does in
	// life: a take of a claim already stale is refused, since every `legion` call of that process
	// is (claimHold's staleRefusesClaim).
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", ID: "outbox:7", Row: 7, Generation: 7})
	if p := h.pending(); !p.awaitsStart() {
		t.Fatalf("the task is %+v, want it taken", p)
	}
	const nextContract = testTakeContract + 1
	h.m.deps.PluginContract = nextContract
	h.m.deps.PluginRelaunchable = true
	// The limiter's token is back by now, so the relaunch runs where it is raised: a launch that
	// runs now is the one whose take-back is made at its decision (replaceNow, launchReplacing).
	h.advance(wakeInterval + wakePart)
	h.store.fail("PutDelivery", errBoom)
	if err := h.handle(StalePlugin{Claim: h.token, Trigger: "sweep"}); !errors.Is(err, errBoom) {
		t.Fatalf("the relaunch whose take-back the store refused = %v, want the store's refusal", err)
	}
	h.store.fail("PutDelivery", nil)

	h.wantStarts(h.token, 1)
	if got := h.claim(); got.PluginRelaunchFor != 0 {
		t.Errorf("the claim is marked for %d after the take-back its store refused, want 0: the launch that mark names never ran",
			got.PluginRelaunchFor)
	}

	// The agent of the process that was never replaced registers again, on the contract it is
	// still running: the first stale registration this claim has had relaunched, so it is
	// relaunched for free and refused as every stale registration is.
	err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: testTakeContract})

	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(testTakeContract, nextContract) {
		t.Fatalf("the re-registration after the refused take-back = %v, want the stale-plugin refusal naming %d and %d", err, testTakeContract, nextContract)
	}
	h.wantBudgets(Budgets{})

	// That relaunch waits its turn, and marks the claim where it runs.
	again := h.wantWaitingWake(WakeLaunch)
	h.advance(again.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 2)
	h.wantBudgets(Budgets{})
	if got := h.claim(); got.PluginRelaunchFor != nextContract {
		t.Errorf("the claim after the relaunch that registration raised is marked for %d, want %d", got.PluginRelaunchFor, nextContract)
	}
}

// The same refusal over a task the worker had taken before the launch parked: the park makes no
// take-back, the process running on until the wake's turn (replaceNow), and a refusal at that
// turn's lifecycle recheck comes before the take-back the turn would make (runWake), so the
// process is kept with its take still standing. Its worker holds the task it took, so nothing
// needs to be written or taken again: the sweep after the refusal leaves the take as it stands.
//
// The negative control is the take-back made at the park again (replaceNow's interrupted ahead
// of the launch): the task is then untaken over the wait and after the refusal, which this test
// reads at the pending task.
func TestTakeOfAProcessARefusedLaunchKeptStandsWithIt(t *testing.T) {
	h := pacedTakeHarness(t, wakeRate)
	h.reach(StateReady)
	store := &unansweredCheckLaunchStore{memStore: h.store}
	h.m.deps.Store = store

	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Row: 7})
	first := h.wantPrompts(1)[0]

	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	if p := h.pending(); !p.awaitsStart() || p.Number != first.Number {
		t.Fatalf("the task after the park is %+v, want task %d's take still standing", p, first.Number)
	}

	store.failing = true
	h.advance(waiting.At.Sub(h.clock.Now()))
	store.failing = false

	h.wantState(StateReady)
	h.wantStarts(h.token, 1)
	if p := h.pending(); !p.awaitsStart() || p.Number != first.Number {
		t.Fatalf("the task after the refused turn is %+v, want task %d's take still standing with the process it was made on", p, first.Number)
	}

	h.observe(runtime.Alive)

	h.wantPrompts(1)
	if p := h.pending(); !p.awaitsStart() || p.Number != first.Number {
		t.Fatalf("the task after the sweep is %+v, want task %d's take still standing", p, first.Number)
	}
}

// The same park, over a claim that holds an untaken task the record no longer owes: its issue
// has left the phase the task was queued for. A newer task does not wait behind such a task: it
// is dropped, its value deleted, and the newer task is queued in its place (queue, dropUnowed),
// so the operator is answered as for a claim holding none. That task is one a person is waiting
// on, so the launch parked above the process it would reach runs where it arrives, as for a task
// that replaces the ladder's (runParkedLaunchNow), and the drop is made before that launch, by
// the same test the queue makes.
//
// The negative control is the drop test removed from runParkedLaunchNow: the queue then drops the
// task and queues the operator's, answered success, while the launch stays parked and the task
// waits out the paced turn, which this test reads at the state and the runtime's starts.
func TestAnOperatorsDeliveryOverATaskTheRecordNoLongerOwesRunsTheDelayedLaunchNowOnTheTakePath(t *testing.T) {
	const task = "look at the production check"
	holds := true
	h := pacedTakeHarness(t, wakeRate, func(d *Deps) {
		d.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) { return holds, nil }
	})
	h.manualTakes()
	h.reach(StateReady)
	replaced := h.locator()
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, ID: "outbox:7", Row: 7})
	if p := h.pending(); p.ID != "outbox:7" || p.taken() {
		t.Fatalf("the claim holds %+v, want the phase task pending untaken: this test proves nothing", p)
	}

	h.observe(runtime.StaleAddress)
	h.wantWaitingWake(WakeLaunch)
	holds = false

	// The task arrives part of the way into the wait, as a person's does.
	h.advance(wakePart)
	h.must(RequestDeliver{Claim: h.token, Task: task})

	h.wantDelayedLaunchRan(replaced)
	if lines := h.logs.lines("the issue has left the phase this task was queued for; it is dropped rather than taken",
		"task=1", "delivery=outbox:7"); len(lines) != 1 {
		t.Fatalf("logged %v, want the take's drop line once for task 1", lines)
	}
	if lines := h.logs.lines(valueDeletedLine, "task=1", "cause="+valueDeletedDropped); len(lines) != 1 {
		t.Fatalf("logged %v, want task 1's value deleted under the drop's cause", lines)
	}
	if p := h.pending(); p.Task != task || p.Number != 2 || p.taken() {
		t.Fatalf("the task is %+v, want the operator's %q pending untaken as task 2 in place of the dropped one", p, task)
	}

	h.relaunched()

	if text := h.mustTake(); text != task {
		t.Fatalf("the take at the process the launch started was answered %q, want the operator's task", text)
	}
}

// The same park, over a claim whose worker's plugin names its task's number, idle after the turn
// of the task it took with that turn's report still to come. queue takes a newer task over such a
// task, whose turn has run: it retires it and queues the newer one in its place. A person is
// waiting on that task, so the launch parked above the process runs where it arrives, as for a
// task the operator's takes the place of untaken, and the retirement is made here, before that
// launch, as queue makes it (runParkedLaunchNow). Run over the task instead, the launch would take
// it back as a cut turn (settle, interrupted), and queue would then refuse the operator's task
// behind it; left parked, it holds the operator's task, which queue did take, until the paced
// turn. So the operator's task is the next process's, taken once, with no word of a cut turn, and
// the task whose turn ran is never taken again.
//
// The negative control is the retirement removed from runParkedLaunchNow: the queue then retires
// the task and queues the operator's, answered success, while the launch stays parked and the
// task waits out the paced turn, which this test reads at the state and the runtime's starts.
func TestAnOperatorsDeliveryOverATaskWhoseTurnRanRunsTheDelayedLaunchNow(t *testing.T) {
	const task = "look at the production check"
	h := pacedTakeHarness(t, wakeRate, currentPlugin)
	h.manualTakes()
	h.reach(StateReady)
	replaced := h.locator()
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.mustTake()
	h.must(StreamTurnStart{Claim: h.token})
	// The repoint comes while the take's turn runs, so the pacing parks its launch over the
	// process; one that came after the turn's end would wait for the turn's report instead (rule
	// two of T3, holdReplacement) and park nothing.
	h.observe(runtime.StaleAddress)
	h.wantWaitingWake(WakeLaunch)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	// The session reports at the turn's end that nothing of its own runs, as Oh My Pi's does, so
	// the launch below ends no work and the operator's task goes as it was given (recordEnd).
	h.reportActivity()
	ran := h.pending()
	if h.state() != StateIdle || !ran.startRecorded() {
		t.Fatalf("the claim is %s holding %+v, want idle over a take whose turn ran: this test proves nothing", h.state(), ran)
	}

	// The task arrives part of the way into the wait, as a person's does.
	h.advance(wakePart)
	h.must(RequestDeliver{Claim: h.token, Task: task})

	h.wantDelayedLaunchRan(replaced)
	if lines := h.logs.lines("supervise: the pending task's turn has run, so the operator's task takes its place",
		fmt.Sprintf("taken=%d", ran.Number), "delivery="+ran.ID); len(lines) != 1 {
		t.Fatalf("logged %v, want the retirement of task %d once", lines, ran.Number)
	}
	if back := h.logs.lines(takenBackLine); len(back) != 0 {
		t.Fatalf("logged %v, want the task whose turn ran never taken back", back)
	}
	if p := h.pending(); p.Task != task || p.Number != ran.Number+1 || p.taken() {
		t.Fatalf("the task is %+v, want the operator's %q pending untaken as task %d in place of the one whose turn ran", p, task, ran.Number+1)
	}

	h.relaunched()

	if text := h.mustTake(); text != task {
		t.Fatalf("the take at the process the launch started was answered %q, want the operator's task", text)
	}
	if sent := h.wantPrompts(2); sent[0].Number != ran.Number || sent[1].Number != ran.Number+1 {
		t.Fatalf("the takes are %+v, want task %d once and then the operator's, task %d", sent, ran.Number, ran.Number+1)
	}
}

// The three parks above, each met by an operator's task whose launch the lifecycle recheck
// refuses: a task whose take's turn ran, an untaken task the record no longer owes, and the task
// a provider error took back, which the operator's task takes the place of where the launch runs.
// The recheck is made before any of that (runParkedLaunchNow), so a refusal leaves the claim as
// the task found it: the pending task in memory and in the store, its value, the timers armed and
// the wake with its turn, and no launch started. The task is answered refused, carrying the
// recheck's reason, so the operator asks again, and that retry, once the recheck passes, is
// decided as the first delivery would have been: the pending task gives way, the launch runs, and
// the operator's task is queued for the process it starts.
//
// The negative control is the code before the change, where the drop, the retirement and the
// replacement ran before the recheck, the wake was taken off the machine, and the refusal ended
// the decision before the row that queues the task: the claim then holds no pending task and no
// wake, which this test reads at the pending task.
func TestAnOperatorsDeliveryOverADelayedLaunchTheLifecycleRefusesChangesNothing(t *testing.T) {
	const task = "look at the production check"
	for _, tc := range []struct {
		name string
		// park is the claim holding the pending task, with a launch parked over its process.
		park func(t *testing.T) *takeHarness
		// gives is the line the retry writes as the pending task gives way.
		gives string
	}{
		{
			name: "a task whose take's turn ran",
			park: func(t *testing.T) *takeHarness {
				h := pacedTakeHarness(t, wakeRate, currentPlugin)
				h.manualTakes()
				h.reach(StateReady)
				h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
				h.mustTake()
				h.must(StreamTurnStart{Claim: h.token})
				// The repoint comes while the take's turn runs, so the pacing parks its launch;
				// one after the turn's end would wait for its report (holdReplacement).
				h.observe(runtime.StaleAddress)
				h.mustQuiet(StreamTurnEnd{Claim: h.token})
				h.reportActivity()
				if ran := h.pending(); h.state() != StateIdle || !ran.startRecorded() {
					t.Fatalf("the claim is %s holding %+v, want idle over a take whose turn ran: this case proves nothing", h.state(), ran)
				}
				return h
			},
			gives: "supervise: the pending task's turn has run, so the operator's task takes its place",
		},
		{
			name: "an untaken task the record no longer owes",
			park: func(t *testing.T) *takeHarness {
				holds := true
				h := pacedTakeHarness(t, wakeRate, func(d *Deps) {
					d.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) { return holds, nil }
				})
				h.manualTakes()
				h.reach(StateReady)
				h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, ID: "outbox:7", Row: 7})
				h.observe(runtime.StaleAddress)
				holds = false
				return h
			},
			gives: "the issue has left the phase this task was queued for; it is dropped rather than taken",
		},
		{
			name: "the task a provider error took back",
			park: func(t *testing.T) *takeHarness {
				h := pacedTakeHarness(t, wakeRate)
				h.reach(StateWorking)
				h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})
				h.reportActivity()
				if owed := h.pending(); !h.m.replaceable(&owed) {
					t.Fatalf("the task the provider error took back is %+v, want one a newer task replaces: this case proves nothing", owed)
				}
				h.observe(runtime.StaleAddress)
				return h
			},
			gives: "supervise: the operator's task replaces the one a provider error took back",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.park(t)
			replaced := h.locator()
			waiting := h.wantWaitingWake(WakeLaunch)
			store := &refusableCheckLaunchStore{memStore: h.store, refuse: true}
			h.m.deps.Store = store
			// The task arrives part of the way into the wait, as a person's does.
			h.advance(wakePart)
			armed := func() map[TimerKind]time.Time {
				h.m.mu.Lock()
				defer h.m.mu.Unlock()
				due := make(map[TimerKind]time.Time, len(h.m.timers))
				for kind, timer := range h.m.timers {
					due[kind] = timer.due
				}
				return due
			}
			held, state, timers := h.pending(), h.state(), armed()
			value, written := h.taskValues().value(h.token)

			err := h.handle(RequestDeliver{Claim: h.token, Task: task})

			if p := h.claim().Pending; p == nil || !reflect.DeepEqual(*p, held) {
				t.Fatalf("the pending task is %+v, want the one the claim held, %+v: a launch the recheck refuses changes nothing", p, held)
			}
			if stored, ok := h.store.delivery(h.token); !ok || !reflect.DeepEqual(stored, held) {
				t.Fatalf("the store holds %+v (%t), want the pending task the claim held, %+v", stored, ok, held)
			}
			if got, ok := h.taskValues().value(h.token); ok != written || got != value {
				t.Fatalf("the value is %+v (%t), want %+v (%t), as the task left it", got, ok, value, written)
			}
			h.wantWakeDueAt(waiting)
			if got := armed(); !reflect.DeepEqual(got, timers) {
				t.Fatalf("the timers armed are %v, want %v: the wake's turn and the task's timers as they were", got, timers)
			}
			h.wantState(state)
			h.wantStarts(h.token, 1)
			var refusal *RefusedError
			if !errors.As(err, &refusal) || refusal.Request != "deliver" || !errors.Is(err, treelifecycle.ErrCleanupReserved) {
				t.Fatalf("the operator's task = %v, want the deliver refused with the recheck's reason, for the operator to ask again", err)
			}

			// The operator asks again once the recheck passes.
			store.refuse = false
			h.must(RequestDeliver{Claim: h.token, Task: task})

			h.wantDelayedLaunchRan(replaced)
			if lines := h.logs.lines(tc.gives); len(lines) != 1 {
				t.Fatalf("logged %v, want task %d giving way once, at the retry", lines, held.Number)
			}
			if p := h.pending(); p.Task != task || p.Number != held.Number+1 || p.taken() {
				t.Fatalf("the task is %+v, want the operator's %q pending untaken as task %d", p, task, held.Number+1)
			}
		})
	}
}

// wantDelayedLaunchRan holds that an operator's task ran the launch parked over the claim's process
// where it arrived (runParkedLaunchNow): the claim is launching, its second start replaced the
// process the gate left running, replaced, no wake waits any more, and the wake line says the
// pacing did not decide when the launch ran.
func (h *takeHarness) wantDelayedLaunchRan(replaced runtime.Locator) {
	h.t.Helper()
	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		h.t.Fatalf("the launch the operator's task ran replaced %+v, want the process the gate left running, %+v",
			resume.Previous, replaced)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		h.t.Fatalf("the claim names wake %+v, want none: an operator's task waits for no turn", held)
	}
	h.wantWakeLine(h.token, "kind=launch", "waited=true", "waitedFor="+wakePart.String(), "paced=false")
}

// A start whose issue pod's grant the pause met (podStartDue) is held launching, past the pacing
// already, as a try the pause met after its write is. A retry under the pause is refused as a retry
// of a launching claim is, and gives the launch back to the pause's gate; a retry once the pause
// has ended runs a fresh try of that launch, once, through the pod's gate again rather than on the
// grant the pause took, with no second wake line and the gate's stop disarmed.
func TestAnOperatorsRetryLetsOutAStartWhosePodGrantThePauseMetOnTheTakePath(t *testing.T) {
	h := newBareTakeHarness(t)
	h.deps.PodStarts = NewPodStarts(h.clock)
	h.deps.PodStarts.post = h.clock.whenStill
	flag, stops := &pauseFlag{}, &stopTransaction{store: h.store}
	h.deps.Paused, h.deps.PauseStopped = flag.Paused, stops.PauseStopped
	first := h.podRole(claim.RoleArchitect, StateSuspended)
	second := h.podRole(claim.RoleImplementer, StateSuspended)
	h.mustPostTo(first.m, RequestResume{Claim: first.token, By: SuspendedByOperator})
	h.wantStarts(first.token, 1)
	h.parks(second, RequestResume{Claim: second.token, By: SuspendedByOperator}, 0)
	flag.set(7)
	h.loadEnds(first)
	testwait.Eventually(t, "the second role's grant to post the pause's stop", func() bool {
		return pauseStopPosted(second) || h.starts(second.token) != 0
	})
	second.m.Wait()
	h.wantStarts(second.token, 0)
	if holder := h.podHolder(); holder != "" {
		t.Fatalf("the pod's start is held by %s after the paused grant, want it free", holder)
	}
	if lines := h.podRecords(podLaunchCutShortLine, second.token); len(lines) != 1 {
		t.Fatalf("cut-short lines of the second = %d, want 1", len(lines))
	} else {
		h.wantAttr(lines[0], "by", "failed launch")
	}
	if !pauseStopPosted(second) {
		t.Fatal("the paused grant did not post a stop")
	}
	parked := second.m.View().Claim.Generation
	stopPosted := func() bool {
		second.m.mu.Lock()
		defer second.m.mu.Unlock()
		_, posted := second.m.timers[TimerPause]
		return posted
	}

	err := h.postTo(second.m, RequestAskedRetry{Claim: second.token, By: SuspendedByOperator})
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateLaunching {
		t.Fatalf("the operator's retry under the pause answered %v, want a refusal naming %s", err, StateLaunching)
	}
	h.wantStarts(second.token, 0)
	if !stopPosted() {
		t.Fatal("the launch the refused retry gave back is held with no stop of the pause's gate armed")
	}

	flag.set(0)
	h.mustPostTo(second.m, RequestAskedRetry{Claim: second.token, By: SuspendedByOperator})

	h.wantGrantedStart(second, 1)
	if c := second.m.View().Claim; c.State != StateLaunching || c.Locator == nil || c.Generation != parked+1 {
		t.Fatalf("the second is %s at generation %d recording %+v, want it launching a fresh try (generation %d) with its process", c.State,
			c.Generation, c.Locator, parked+1)
	}
	if holder := h.podHolder(); holder != second.token {
		t.Fatalf("the pod's start is held by %q, want the second's load to hold it", holder)
	}
	if stopPosted() {
		t.Fatal("the gate's stop is still armed over a start the retry let out")
	}
	stops.wantStops(t)
	h.wantWakeLine(second.token, "kind=launch", "paced=false")

	// The process from the retried launch must be able to take its first
	// numbered task, rather than inherit the paused grant's stopped state.
	h.m, h.token = second.m, second.token
	h.connect()
	h.registered(second)
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: second.session})
	h.taskTheAgentTook()
}

// A take-back the store refuses where a launch that runs now is decided leaves the claim exactly
// as it stood, task included: the replacement returns with the claim's process kept, nothing
// relaunched and no wake raised (replaceNow, launchReplacing, interrupted), and the task is still
// taken under the id the store holds. A claim that dropped the take in memory while the store
// kept it would answer the worker's next take from a record nobody holds, and serve no run for
// the turn the worker is about to start. (A launch the pacing parks makes no take-back there:
// TestDelayedRelaunchKeepsTheTakeUntilTheWakesTurn.)
func TestATakeBackTheStoreRefusesWhereTheLaunchIsDecidedRetiresNoTask(t *testing.T) {
	const task = "implement the plan"
	h := pacedTakeHarness(t, 0)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: task, ID: "outbox:7", Row: 7, Generation: 7})
	sent := h.pending()
	kept := h.locator()

	h.store.fail("PutDelivery", errBoom)
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: kept, Kind: runtime.StaleAddress, At: h.clock.Now()}}); !errors.Is(err, errBoom) {
		t.Fatalf("the repoint whose take-back the store refused = %v, want the store's refusal", err)
	}

	h.wantStarts(h.token, 1)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim names wake %+v, want none: the replacement stopped at its take-back", held)
	}
	if got := h.claim(); got.Locator == nil || *got.Locator != kept {
		t.Fatalf("the claim records %+v, want the process it still runs, %+v", got.Locator, kept)
	}
	p := h.claim().Pending
	if p == nil {
		t.Fatal("the claim holds no task after the take-back its store refused, want the one its worker is on")
	}
	if p.ID != sent.ID || p.Task != task || !p.awaitsStart() {
		t.Fatalf("the task after the refused take-back is %+v, want %s taken as the store holds it", p, sent.ID)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d, want the task's 7", run)
	}
}

// The same recheck, met by an operator's task over a parked plugin-refresh wake whose fact is gone:
// the claim started a turn of its own inside the wait, so the wake relaunches nothing
// (refreshOverturned, runWake) and there is no launch for the recheck to refuse. The task spends
// the wake as its turn would, with no recheck made, and is queued over the claim as it stands,
// though the recheck would refuse a launch: decision 9's refusal that changes nothing is for a
// launch that runs (runParkedLaunchNow). The claim keeps its process and its turn.
//
// The negative control is the head before this change (a7d7d94e), whose recheck comes before the
// re-read of the wake: the operator's task is refused with the recheck's reason over a launch that
// would not have run, and the wake still waits, which this test reads at the answer and the wake.
func TestAnOperatorsDeliveryOverAnOverturnedRefreshWakeIsQueuedWhereTheLifecycleRefuses(t *testing.T) {
	const task = "look at the production check"
	h := pacedTakeHarness(t, wakeRate)
	h.manualTakes()
	h.reach(StateReady)
	h.m.deps.PluginContract = testTakeContract + 1
	h.m.deps.PluginRelaunchable = true
	kept := h.locator()

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	h.wantWaitingWake(WakePluginRefresh)
	// The claim starts a turn of its own inside the wait, so the refresh would cut that turn off:
	// the fact it was raised for, an idle claim on a stale plugin, is gone.
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.m.deps.Store = &refusableCheckLaunchStore{memStore: h.store, refuse: true}

	// The task arrives part of the way into the wait, as a person's does.
	h.advance(wakePart)
	if err := h.handle(RequestDeliver{Claim: h.token, Task: task}); err != nil {
		t.Fatalf("the operator's task = %v, want it queued: the wake it met launches nothing, so no recheck refuses it", err)
	}

	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim names wake %+v, want none: the operator's task spent the wake whose fact is gone", held)
	}
	if lines := h.logs.lines("supervise: the fact this claim's plugin refresh was raised for is gone"); len(lines) != 1 {
		t.Fatalf("logged %v, want one line saying why the wake relaunched nothing", lines)
	}
	h.wantState(StateWorking)
	h.wantStarts(h.token, 1)
	h.wantCalls("Resume", 0)
	if got := h.claim(); got.Locator == nil || *got.Locator != kept {
		t.Fatalf("the claim records %+v, want the process whose turn runs, %+v", got.Locator, kept)
	}
	if p := h.pending(); p.Task != task || p.taken() {
		t.Fatalf("the claim holds %+v, want the operator's %q queued untaken", p, task)
	}
}
