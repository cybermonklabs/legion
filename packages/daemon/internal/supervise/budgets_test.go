package supervise

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLaunchFailuresRunOutIntoFailed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.launch()
	h.observe(runtime.Gone)
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 2})

	h.observe(runtime.Gone)

	h.wantState(StateFailed)
	h.wantBudgets(Budgets{LaunchFailures: 3})
	h.wantCalls("Spawn", 3)
	if h.claim().Locator != nil || h.clock.Live() != 0 {
		t.Errorf("failed claim %+v with %d timers, want no locator and nothing armed", h.claim(), h.clock.Live())
	}
	if stored := h.store.load(testToken); stored.State != StateFailed {
		t.Errorf("stored state %s, want failed", stored.State)
	}
}

// A worker that dies with work outstanding — its task's turn running, or the task pending, re-sent
// after an earlier death — is relaunched with that task, and the relaunch reaches ready again
// whatever killed it, so ready cannot bound those deaths. An agent that dies each time before it
// completes a turn — in the task's turn, or ready with the re-sent task not yet begun — is failed at
// the launch failure limit, where the workflow holds its issue, instead of relaunched for ever. Its
// task stays pending, for the retry to send.
func TestAnAgentThatDiesWithWorkOutstandingIsFailedAtTheLimit(t *testing.T) {
	t.Parallel()
	for name, beforeDeath := range map[string]func(*harness){
		"dies in each turn of its task": func(h *harness) {
			h.must(StreamTurnStart{Claim: testToken})
			h.wantState(StateWorking)
		},
		"dies ready, before the re-sent task's turn": func(h *harness) { h.wantState(StateReady) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			h.must(StreamTurnStart{Claim: testToken})
			limit := testLimits().LaunchFailures
			for death := 1; death < limit; death++ {
				h.observe(runtime.Gone)
				h.relaunched()
				beforeDeath(h)
			}
			launches := len(h.calls("Resume"))

			h.observe(runtime.Gone)

			h.wantState(StateFailed)
			h.wantCalls("Resume", launches)
			h.wantBudgets(Budgets{Deaths: limit})
			stored := h.store.load(testToken)
			if stored.State != StateFailed || stored.Budgets.Deaths != limit || stored.Pending == nil {
				t.Errorf("stored claim %s with budgets %+v and pending %+v, want it failed at %d deaths with its task kept",
					stored.State, stored.Budgets, stored.Pending, limit)
			}
		})
	}
}

// A death the daemon's orphan sweep reports again, over the process a refused relaunch left the
// claim standing on, is the one death read twice and is charged once (died). The refusal
// kept that dead process and wrote nothing of the claim (relaunchRefused), and what brings such
// a claim back is the next report of the same process: the runtimes stop watching a process once
// they have reported it gone, so that report is the sweep's (the daemon's reconcileOrphans).
//
// The rows are the three the second charge decides. Over a claim's first death it only
// miscounts; over the death its budget would run out on it costs the claim what
// Claim.DeathCharged states. The negative control for those two is the charge made again: the
// second row's claim then comes out failed, with its deaths at the limit, for one dead process.
//
// The third row is the death that had nothing to charge, which is as much a decision made as a
// death charged (died): a claim working a turn of its own with no task owes none, so chargeDeath
// counts nothing, and the task queued while that claim stands over its dead process arrived
// after the process died. Charged at the next report of it, that death would be counted against
// a task the process never had, and the claim would be one death nearer to failing for a crash
// it never had under that task. The negative control is a record kept only where a death was
// counted: the third row's claim then comes back from the sweep's second report carrying one.
func TestADeathReportedAgainOverTheKeptProcessIsChargedOnce(t *testing.T) {
	t.Parallel()
	limit := testLimits().LaunchFailures
	for _, row := range []struct {
		name string
		// before is how many deaths the claim's task already carries when the one below is
		// reported twice.
		before int
		// task is whether the claim holds the task its process dies in the turn of. The death is
		// charged either way on this release, since a turn in flight is work outstanding whether
		// or not a delivery is still owed for it (chargeDeath, dispatch://INFRA-714/spec R7); the
		// task a claim holding none is given after the refusal is one the dead process never had.
		task bool
	}{
		{"the claim's first death", 0, true},
		{"the death its budget would run out on", limit - 2, true},
		{"a death in a turn no delivery is owed for, and a task given after it", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			// The death is charged once whatever the claim holds: the turn the harness starts
			// below is open when the process dies, which is work outstanding on this release.
			deaths := row.before + 1
			h := newHarness(t)
			h.reach(StateReady)
			if row.task {
				h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			}
			h.must(StreamTurnStart{Claim: testToken})
			for range row.before {
				h.observe(runtime.Gone)
				h.relaunched()
				h.must(StreamTurnStart{Claim: testToken})
			}
			dead := h.locator()
			store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			h.m.deps.Store = store

			// The first report charges the death and raises the relaunch, and the lifecycle
			// recheck the store will not answer refuses it: the refusal goes back to the report
			// that raised it and leaves the claim over its dead process.
			gone := RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}
			if err := h.handle(gone); err == nil {
				t.Fatal("the relaunch the death raised was taken, want the lifecycle recheck's refusal of it")
			}

			h.wantState(StateWorking)
			h.wantBudgets(Budgets{Deaths: deaths})
			if got := h.claim(); got.Locator == nil || *got.Locator != dead || !got.ProcessGone {
				t.Fatalf("the refused claim records %+v with ProcessGone %v, want the dead process it kept, %+v, reported gone",
					got.Locator, got.ProcessGone, dead)
			}
			if !row.task {
				h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			}

			// The sweep reports that same process again, which raises the relaunch the refusal
			// left owing. It is the one death the claim has already made its decision for.
			store.failing = false
			h.must(gone)

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: deaths})
			h.relaunched()
		})
	}
}

// A death charged before a daemon restart is charged no second time after it. The claim is the
// one both recovery doors are read over: working in the store, standing over the process a
// report found dead, with the relaunch that would replace it refused and nothing but the
// daemon's own orphan sweep to bring it back (Claim.ProcessGone). A restart builds its machine
// again from the store alone, so what that store holds of the death already charged is the
// whole of what the sweep's first report after the restart reads (Claim.DeathCharged, died).
//
// The walk charges the claim's deaths up to one below the limit, so the row measures the end a
// second charge brings rather than a count, and what that end costs is Claim.DeathCharged's.
// The negative control is the record kept in memory alone: the claim then comes out of the
// restart failed, with its deaths at the limit, for one dead process.
//
// The store is read where the charge is made, before the restart, so the same control reaches
// the write itself: died writes the charge with the count it charged, before the relaunch it
// raises, and no step of this window writes the claim after it — the refusal keeps the claim
// exactly as it stands, and a parked relaunch writes nothing until its turn.
func TestADeathChargedBeforeARestartIsNotChargedAgainAfterIt(t *testing.T) {
	t.Parallel()
	limit := testLimits().LaunchFailures
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	for range limit - 2 {
		h.observe(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
	}

	// The death below is the claim's last before the limit, and the lifecycle recheck the store
	// will not answer refuses the relaunch it raises: the claim is left working over its dead
	// process, which is where the restart finds it.
	dead := h.locator()
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); err == nil {
		t.Fatal("the relaunch the death raised was taken, want the lifecycle recheck's refusal of it")
	}
	h.wantState(StateWorking)
	h.wantBudgets(Budgets{Deaths: limit - 1})

	// died wrote the charge with the count it charged, before the relaunch it raised.
	stored := h.store.load(testToken)
	if stored.Budgets.Deaths != limit-1 || !stored.DeathCharged {
		t.Fatalf("the stored claim carries %d deaths with DeathCharged %v, want %d with the charge recorded: the restart reads this and nothing else",
			stored.Budgets.Deaths, stored.DeathCharged, limit-1)
	}

	h.restart()
	if restored := h.claim(); restored.State != StateWorking || restored.Locator == nil || *restored.Locator != dead {
		t.Fatalf("the restored claim is %s recording %+v, want it working over the dead process %+v",
			restored.State, restored.Locator, dead)
	}

	// The sweep's first report after the restart is the second report of that one death: it
	// raises the relaunch the refusal left owing, and charges no death for it.
	h.must(gone)

	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: limit - 1})
	h.wantState(StateLaunching)
	h.relaunched()
}

// A report that finds the claim's process running clears the charge in the store, and that
// write is the only thing that keeps the clear over a running process (judge, reportedProcess):
// the window a refused relaunch leaves the claim in is written by no step of its own, so a
// clear made in memory alone dies with the daemon that made it. The negative control is the
// clear left unwritten: the restart after it reads a charge for a process that is running, and
// the death that process dies next is read as a death already charged and charged nothing,
// which is a crash loop the deaths limit no longer bounds (Claim.DeathCharged).
func TestAReportThatFindsTheProcessRunningClearsTheStoredCharge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	// The claim both recovery doors read: standing over the process a report found dead, with
	// that death's decision recorded and the relaunch it raised refused.
	dead := h.locator()
	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); err == nil {
		t.Fatal("the relaunch the death raised was taken, want the lifecycle recheck's refusal of it")
	}

	// A restart builds the claim from the store alone, so it is the stored charge that stands.
	h.restart()
	if restored := h.claim(); !restored.DeathCharged {
		t.Fatalf("the restored claim carries DeathCharged %v, want the charge the store holds", restored.DeathCharged)
	}

	// The sweep's next pass finds that same process running after all.
	h.observe(runtime.Alive)

	if stored := h.store.load(testToken); stored.DeathCharged {
		t.Fatal("the stored claim still carries the charge of a process that is running, want it cleared: the death that process dies next is a death of its own")
	}
}

// A death whose take-back write the store refused is charged at the report that does take the
// task back, and that report is the next one of the same dead process: the first report ends on
// the write, before the charge, and leaves the claim over the process it still records (died,
// interrupted). So the deaths limit still bounds a crash loop when every take-back write fails,
// which is what this walks — the claim dies, is relaunched and dies again, each death reported
// twice — and the claim comes out failed at the limit with its task kept.
//
// The negative control is the skip keyed on the report rather than on the charge: the second
// report then reads the death as one already charged, every death costs a launch failure alone,
// the deaths budget stays at zero, and the claim relaunches for ever.
func TestADeathWhoseTakeBackWriteFailedIsChargedAtTheReportThatTakesItBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	limit := testLimits().LaunchFailures

	for death := 1; death <= limit; death++ {
		// The report that finds the process gone cannot write the take-back, so it charges
		// nothing and leaves the claim working over that process.
		h.store.fail("PutDelivery", errBoom)
		gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
		if err := h.handle(gone); err == nil {
			t.Fatalf("death %d reported success with the take-back write failing", death)
		}
		h.wantState(StateWorking)
		h.wantBudgets(Budgets{Deaths: death - 1})

		// The sweep reports the same process again, and that report takes the task back and
		// charges the death.
		h.store.fail("PutDelivery", nil)
		h.must(gone)

		if death == limit {
			break
		}
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: death})
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
	}

	h.wantState(StateFailed)
	h.wantBudgets(Budgets{Deaths: limit})
	if stored := h.store.load(testToken); stored.State != StateFailed || stored.Pending == nil {
		t.Fatalf("stored claim %s with pending %+v, want it failed at the deaths limit with its task kept",
			stored.State, stored.Pending)
	}
}

// A process that dies before its agent is ready is a launch failure, however much work the claim
// holds: Deaths counts only deaths after ready, so a boot death after earlier deaths with work is
// charged once, to LaunchFailures, and does not bring the claim nearer the deaths limit.
func TestADeathBeforeReadyIsALaunchFailureNotADeath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	h.wantState(StateLaunching)

	h.observe(runtime.Gone)

	h.wantBudgets(Budgets{LaunchFailures: 2, Deaths: 1})
}

// A turn that ends is the end of the work the deaths were charged against, whatever started that
// turn: an agent that got through a turn after being killed is making progress, and only deaths
// that keep a turn from ending should ever fail a claim. A notice's turn colliding with the
// re-send is refused busy and leaves the interrupted task still waiting, and its end clears the
// deaths all the same (dispatch://INFRA-714 R6).
func TestATurnThatEndsClearsTheDeathsEvenWhenItNeverRanTheTask(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)
	h.relaunched()
	resent := h.wantPrompts(2)[1].DeliveryID
	h.wantBudgets(Budgets{Deaths: 1})

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamLateRefusal{Claim: testToken, DeliveryID: resent, Error: busyWords, Outcome: runtime.OutcomeAgentBusy})
	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.pending(); !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task still waiting", p)
	}
	h.wantBudgets(Budgets{})
}

// A task that ends some other way than its turn's end — the daemon's suspension a transition or a
// close sends, held for the turn and run when the process dies first — takes its deaths with it:
// the claim's next round starts its count afresh. (An operator's forced stop does not end the task:
// it goes back interrupted for the operator's resume.)
func TestATaskThatEndsTakesItsDeathsWithIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "round one", Phase: "implementing", Generation: 5})
	h.must(StreamTurnStart{Claim: testToken})
	for range testLimits().LaunchFailures - 1 {
		h.observe(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
	}
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}
	h.observe(runtime.Gone)
	h.wantState(StateSuspended)
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v after the daemon's suspension, want the finished phase's task retired", p)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "round two", Phase: "implementing", Generation: 6})
	h.relaunched()
	h.must(StreamTurnStart{Claim: testToken})
	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
}

// Deaths are counted until the agent next completes a turn, so an agent that finishes each
// re-sent task after the death that interrupted it is relaunched every time: a pod lost now and
// then to its node is not a broken agent.
func TestACompletedTurnAfterEachDeathKeepsTheClaimRelaunching(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	for range 2 * testLimits().LaunchFailures {
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		h.must(StreamTurnStart{Claim: testToken})
		h.observe(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
		h.wantState(StateIdle)
	}
	h.wantBudgets(Budgets{})
}

// A parked agent — idle, with nothing pending — that the environment kills now and then (a node
// drained, a pod evicted) is relaunched each time: with no work outstanding its deaths strand
// nothing, so they are not counted against it.
func TestAParkedAgentWithNothingPendingIsRelaunchedHoweverOftenItDies(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	for range 2 * testLimits().LaunchFailures {
		h.observe(runtime.Gone)
		h.relaunched()
	}
	h.wantState(StateReady)
	h.wantBudgets(Budgets{})
}

// A claim that fails on a process it still records — found dead, the budget spent — has that
// process suspended, so nothing of it keeps holding a node until its tree closes.
func TestAFailedClaimSuspendsTheProcessItStillRecords(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	var dead runtime.Locator
	for range 3 {
		dead = h.locator()
		h.observe(runtime.Gone)
	}

	h.wantState(StateFailed)
	if suspends := h.wantCalls("Suspend", 1); suspends[0].Locator != dead {
		t.Errorf("suspended %+v, want the process the claim failed on %+v", suspends[0].Locator, dead)
	}
	h.wantCalls("Release", 0)
}

// A suspension that fails there is logged and the claim fails anyway: it is never left in the state
// it was in, relaunching nothing and waiting on a process nobody watches.
func TestAFailedClaimWhoseSuspendFailsStillFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.FailSuspend(errBoom)
	for range 3 {
		h.observe(runtime.Gone)
	}

	h.wantState(StateFailed)
	if stored := h.store.load(testToken); stored.State != StateFailed || stored.Locator != nil {
		t.Errorf("stored %+v, want the failure persisted with no locator", stored)
	}
	if lines := h.logs.lines("suspend", errBoom.Error()); len(lines) != 1 {
		t.Errorf("logged %v, want the failed suspension named once", lines)
	}
}

func TestASpawnTheRuntimeRefusesIsALaunchFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})

	h.must(RequestSpawn{Claim: testToken})

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Spawn", 2)
	if h.generation() != 2 {
		t.Errorf("generation %d, want the retry's 2", h.generation())
	}
}

// A Spawn the runtime refuses while the launch's own context is alive is the runtime's failure
// (TestASpawnTheRuntimeRefusesIsALaunchFailure): a Sandbox try that runs out of its LaunchBound
// returns one such error. A Spawn that ends with the launch's context — the daemon's stop — is
// not: the machine reads its context's error, charges the claim nothing, tries again nothing, and
// leaves the claim launching at the same generation with no process recorded, for the next boot
// to launch again, saying so in the log.
func TestASpawnCutShortByItsContextIsChargedNothing(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	gated := &gatedSpawn{Runtime: h.rt, entered: make(chan struct{}, 1), release: make(chan struct{})}
	h.deps.Runtime = gated
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	ctx, cancel := context.WithCancel(h.ctx)
	launched := make(chan error, 1)
	go func() { launched <- h.m.Handle(ctx, RequestSpawn{Claim: testToken}) }()
	select {
	case <-gated.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the launch never reached the runtime")
	}
	cancel()

	select {
	case err := <-launched:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the cut-short launch returned %v, want its context's cancellation", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the launch did not end with its context")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	// The gate answered the one try itself, so the fake behind it recorded no Spawn; a retry would
	// have entered the gate again before Handle returned.
	select {
	case <-gated.entered:
		t.Fatal("the machine tried the launch again after its context ended")
	default:
	}
	if h.generation() != 1 || h.claim().Locator != nil {
		t.Errorf("claim %+v, want generation 1 with no process recorded", h.claim())
	}
	if lines := h.logs.lines("launch cut short; its context ended"); len(lines) != 1 {
		t.Errorf("logged %v, want the launch cut short by its context once", lines)
	}
	if lines := h.logs.lines("launch failed"); len(lines) != 0 {
		t.Errorf("logged %v, want no launch failure", lines)
	}
}

func TestSpawnsTheRuntimeKeepsRefusingEndInFailed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})

	err := h.handle(RequestSpawn{Claim: testToken})

	if !errors.Is(err, errBoom) {
		t.Errorf("spawn returned %v, want the runtime's last refusal", err)
	}
	h.wantState(StateFailed)
	h.wantBudgets(Budgets{LaunchFailures: 3})
	h.wantCalls("Spawn", 3)
	h.wantCalls("Suspend", 0)
}

// testLaunchBackoff is the first wait before a launch tried again after a charged launch failure
// in every machine the harness builds (Timeouts.LaunchBackoff). The harness's clock records each
// wait rather than waiting it, so it costs the suite nothing.
const testLaunchBackoff = 2 * time.Second

// Each try that follows a charged launch failure waits first, doubling, so a fault that lasts a
// moment cannot spend a claim's whole launch budget in that moment: the second try waits between
// half the first step of the backoff and the whole of it, the third between the whole of it and
// twice it. That holds for a launch the runtime refuses, which the launch tries again itself, and
// for a process that dies before its agent is ready, which relaunches after its charge.
func TestChargedLaunchFailuresAreSpacedByTheBackoff(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(*harness){
		"a launch the runtime refuses": func(h *harness) {
			h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})
			if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, errBoom) {
				t.Fatalf("spawn returned %v, want the runtime's last refusal", err)
			}
		},
		"a process that dies before its agent is ready": func(h *harness) {
			h.launch()
			h.observe(runtime.Gone)
			h.observe(runtime.Gone)
			h.observe(runtime.Gone)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)

			fail(h)

			h.wantState(StateFailed)
			h.wantBudgets(Budgets{LaunchFailures: 3})
			h.clock.mu.Lock()
			slept := slices.Clone(h.clock.slept)
			h.clock.mu.Unlock()
			if len(slept) != 2 {
				t.Fatalf("the machine waited %v before its tries, want two waits, before the second try and the third", slept)
			}
			for i, step := range []time.Duration{testLaunchBackoff, 2 * testLaunchBackoff} {
				if slept[i] < step/2 || slept[i] > step {
					t.Errorf("wait %d before try %d was %s, want between %s and %s", i+1, i+2, slept[i], step/2, step)
				}
			}
		})
	}
}

// A charged launch failure is written before the backoff waits, so the daemon's stop during the
// wait forgives nothing: the claim is stored launching, with the charge, for the next boot to
// launch again.
func TestAChargeOutlivesADaemonStopDuringTheBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})
	stopping, stop := context.WithCancel(h.ctx)
	defer stop()
	// The daemon stops once the charged try is written, so its backoff is cut short.
	h.store.onPut = func(c Claim) {
		if c.Budgets.LaunchFailures == 1 {
			stop()
		}
	}

	if err := h.m.Handle(stopping, RequestSpawn{Claim: testToken}); !errors.Is(err, context.Canceled) {
		t.Fatalf("spawn whose backoff the stop cut short = %v, want the stop's context error", err)
	}

	h.wantCalls("Spawn", 1)
	if stored := h.store.load(testToken); stored.State != StateLaunching || stored.Budgets.LaunchFailures != 1 || stored.Locator != nil {
		t.Fatalf("stored claim after a stop in the backoff = %s with budgets %+v and locator %v, want launching with the charge and no process",
			stored.State, stored.Budgets, stored.Locator)
	}
}

func TestALaunchWhoseSpecCannotBeBuiltIsALaunchFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.specs.err = errBoom

	err := h.handle(RequestSpawn{Claim: testToken})

	if !errors.Is(err, errBoom) {
		t.Errorf("spawn returned %v, want the spec's error", err)
	}
	h.wantState(StateFailed)
	h.wantCalls("Spawn", 0)
}

// A spec that waits for what it reads (ErrLaunchWaits: a reviewer's GitHub read that got no
// answer, or a head the store has not recorded yet) starts nothing and charges nothing, where the
// refusal above is charged at every try until the claim fails: the claim stays launching with the
// wait on it, and the same launch is tried again at the probe interval and starts once the read
// answers.
func TestALaunchWhoseSpecWaitsChargesNothingAndIsTriedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.specs.err = errors.Join(errors.New("GitHub answered pull request #42 at another head than the record's"), ErrLaunchWaits)

	if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, ErrLaunchWaits) {
		t.Fatalf("spawn whose spec waits = %v, want the spec's wait", err)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.wantCalls("Spawn", 0)
	if c := h.claim(); !strings.Contains(c.LastStartFailure, "another head than the record's") {
		t.Errorf("the waiting claim records %q as its last start failure, want the spec's wait", c.LastStartFailure)
	}

	h.specs.err = nil
	h.advance(testProbe)
	h.wantCalls("Spawn", 1)
	h.wantBudgets(Budgets{})
}

// A launch whose GitHub token GitHub refused (runtime.CredentialRefused: the App's installation on
// the owner is missing or suspended) starts nothing and charges nothing, where a refusal of any
// other kind is charged at every try until the claim fails: the claim stays launching with the
// refusal as its last start failure, which its start's obligation records too, and the launch is
// held and tried again each credentialHoldRetry, past the launch budget, until the token is minted.
// The decision answers no error, as a try parked at its pod's gate answers none: its caller reads
// the claim launching, as it is.
func TestALaunchWhoseGitHubTokenIsRefusedIsHeldChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const refusal = "the implement App's github_apps.implement.token_command released no installation on acme: " +
		"agent-secrets: github app has no installation on acme"
	refused := fake.SpawnResult{Err: fmt.Errorf("spawn %s: write the github credential: %w", testToken,
		&runtime.CredentialRefused{Err: errors.New(refusal)})}
	withPreviousTree := fake.SpawnResult{Err: errors.Join(refused.Err, runtime.ErrPreviousTreeInUse)}
	h.rt.ScriptSpawn(withPreviousTree, refused, refused, refused)
	obligation := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}
	var recorded []string
	h.m.deps.RecordStartFailure = func(_ context.Context, _ claim.Token, got StartObligation, _ uint64, text string) (bool, error) {
		if got == obligation {
			recorded = append(recorded, text)
		}
		return true, nil
	}

	if err := h.handle(RequestSpawn{Claim: testToken, Start: StartWork{Phase: phase.Implementing, Generation: 1, Obligation: obligation}}); err != nil {
		t.Fatalf("spawn whose GitHub token is refused = %v, want no error: the launch is held", err)
	}
	for try := 1; ; try++ {
		h.wantCalls("Spawn", try)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		c := h.claim()
		if !strings.Contains(c.LastStartFailure, refusal) || len(c.LaunchFailureTimes) != 0 {
			t.Fatalf("try %d: the held claim records start failure %q and failed launches %v, want the refusal and none charged",
				try, c.LastStartFailure, c.LaunchFailureTimes)
		}
		if len(recorded) != try || !strings.Contains(recorded[try-1], refusal) {
			t.Fatalf("try %d: the start's obligation recorded %q, want the refusal at each try", try, recorded)
		}
		if try == 4 {
			break
		}
		h.advance(credentialHoldRetry - time.Millisecond)
		h.wantCalls("Spawn", try)
		h.advance(time.Millisecond)
	}

	h.advance(credentialHoldRetry)
	h.wantCalls("Spawn", 5)
	h.wantBudgets(Budgets{})
	if c := h.claim(); c.State != StateLaunching || c.Locator == nil {
		t.Fatalf("the claim is %s with locator %v once GitHub minted its token, want launched", c.State, c.Locator)
	}
	if held, faults := h.logs.lines(credentialHeldLine), h.logs.lines("supervise: timer"); len(held) != 4 || len(faults) != 0 {
		t.Errorf("the hold logged %d hold lines and the timer faults %q, want a hold line at each of its 4 tries and no fault", len(held), faults)
	}
}

// A launch whose GitHub token could not be minted for a reason a later try may not meet
// (runtime.CredentialWaits: an outage, a rate limit, a token_command failure that does not say
// which) starts nothing and charges nothing: the same launch is tried again after the launch
// backoff, which doubles with each wait in a row, or after the Retry-After GitHub's rate limit asked
// for where that is longer, past the launch budget, until the token is minted.
func TestALaunchWhoseGitHubTokenWaitsBacksOffHonouringRetryAfterChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	waits := func(retryAfter time.Duration, why string) fake.SpawnResult {
		return fake.SpawnResult{Err: fmt.Errorf("spawn %s: write the github credential: %w", testToken,
			&runtime.CredentialWaits{Err: errors.New(why), RetryAfter: retryAfter})}
	}
	const outage = "GitHub App token exchange failed (502)"
	h.rt.ScriptSpawn(waits(0, outage), waits(0, outage), waits(10*time.Minute, "you have exceeded a secondary rate limit"), waits(0, outage))
	recorded := 0
	h.m.deps.RecordStartFailure = func(context.Context, claim.Token, StartObligation, uint64, string) (bool, error) {
		recorded++
		return true, nil
	}
	obligation := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}

	if err := h.handle(RequestSpawn{Claim: testToken, Start: StartWork{Phase: phase.Implementing, Generation: 1, Obligation: obligation}}); err != nil {
		t.Fatalf("spawn whose GitHub token waits = %v, want no error: the launch waits", err)
	}
	if c := h.claim(); !strings.Contains(c.LastStartFailure, outage) {
		t.Fatalf("the waiting claim records %q as its last start failure, want the outage", c.LastStartFailure)
	}
	// Each wait is drawn from between half its step and the whole of it (backoff.Wait), the step
	// doubling from the launch backoff; the rate limit's 10 minutes outlast its step. A wait runs
	// from its try, the moment the claim recorded that try's failure.
	for try, wait := range []struct{ least, most time.Duration }{
		{testLaunchBackoff / 2, testLaunchBackoff},
		{testLaunchBackoff, 2 * testLaunchBackoff},
		{10 * time.Minute, 10 * time.Minute},
		{4 * testLaunchBackoff, 8 * testLaunchBackoff},
	} {
		h.wantCalls("Spawn", try+1)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		tried := h.claim().LastStartFailureAt
		h.advance(tried.Add(wait.least - time.Millisecond).Sub(h.clock.Now()))
		h.wantCalls("Spawn", try+1)
		h.advance(tried.Add(wait.most).Sub(h.clock.Now()))
	}
	h.wantCalls("Spawn", 5)
	h.wantBudgets(Budgets{})
	if c := h.claim(); c.Locator == nil || len(c.LaunchFailureTimes) != 0 || recorded != 0 {
		t.Fatalf("the claim has locator %v, failed launches %v and %d recorded start failures once its token was minted, want launched with none",
			c.Locator, c.LaunchFailureTimes, recorded)
	}
	if waited, faults := h.logs.lines(credentialWaitLine), h.logs.lines("supervise: timer"); len(waited) != 4 || len(faults) != 0 {
		t.Errorf("the wait logged %d wait lines and the timer faults %q, want a wait line at each of its 4 tries and no fault", len(waited), faults)
	}
}

// A spec whose build met GitHub's trouble on a mint waits as a launch's own mint does
// (runtime.CredentialWaits), however else its builder marked it: a reviewer's read of its pull
// request whose token mint met a rate limit is also a spec that waits for what it reads
// (ErrLaunchWaits), whose retry comes at the probe interval, as does a previous tree still in
// use. The launch is tried again only once the 10 minutes GitHub asked for have passed.
func TestASpecWhoseMintMetARateLimitWaitsItsRetryAfter(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.specs.err = fmt.Errorf("read pull request #42: mint the implement App token for acme: %w: %w: %w",
		&runtime.CredentialWaits{Err: errors.New("you have exceeded a secondary rate limit"), RetryAfter: 10 * time.Minute},
		ErrLaunchWaits, runtime.ErrPreviousTreeInUse)

	if err := h.handle(RequestSpawn{Claim: testToken}); err != nil {
		t.Fatalf("spawn whose spec's mint met a rate limit = %v, want no error: the launch waits", err)
	}
	h.specs.err = nil
	h.advance(testProbe)
	h.advance(10*time.Minute - testProbe - time.Millisecond)
	h.wantCalls("Spawn", 0)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})

	h.advance(time.Millisecond)
	h.wantCalls("Spawn", 1)
	h.wantBudgets(Budgets{})
}

// A launch with no start's obligation (an operator's spawn, the controller, or a relaunch after its
// process ran) has no obligation whose deadline tells anyone of a launch that never starts, so its
// hold or its wait on its GitHub token ends credentialWaitBound after its first hold or wait: the
// claim fails at its first try at or after that hour that still meets a hold or a wait, which
// GitHub's Retry-After can put past the hour, as a claim whose launch budget ran out, with
// GitHub's last answer as its failure. A launch whose start's obligation holds it goes on being
// held past that hour: the obligation's deadline tells its owner and the controller. A relaunch
// after its process died counts its hour from its own first hold, not from the holds of the launch
// that started that process, and a launch held again after a charged failure counts its hour from
// that new hold.
func TestAHeldLaunchOfNoStartsWorkFailsAtItsBound(t *testing.T) {
	t.Parallel()
	const refusal = "agent-secrets: github app has no installation on acme"
	const limit = "you have exceeded a secondary rate limit"
	obligation := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}
	work := StartWork{Phase: phase.Implementing, Generation: 1, Obligation: obligation}
	refused := &runtime.CredentialRefused{Err: errors.New(refusal)}
	for _, tc := range []struct {
		name  string
		start StartWork
		// died is a launch held for 40 minutes, whose process then runs idle for 30 and dies, so the
		// hold under test is its relaunch's; failedBetween is a launch held for 50 minutes whose
		// next try fails for a reason of its own, which is charged, so the hold under test is the
		// try after that.
		died, failedBetween bool
		answer              error
		// retry is how long after each try the next comes: credentialHoldRetry for a hold, the
		// Retry-After GitHub named for this wait, which outlasts the launch backoff.
		retry time.Duration
		// fails is the cause the claim fails with at the first try at or after its hour, and ""
		// for a claim that goes on being held.
		fails FailureCause
	}{
		{name: "an operator's spawn held", answer: refused, retry: credentialHoldRetry, fails: failureCause(runtime.OutcomeLaunchFailed)},
		{name: "a start's work held", start: work, answer: refused, retry: credentialHoldRetry},
		{name: "an operator's spawn waiting out GitHub's rate limit", retry: 25 * time.Minute, fails: failureCause(runtime.OutcomeLaunchFailed),
			answer: &runtime.CredentialWaits{Err: errors.New(limit), RetryAfter: 25 * time.Minute}},
		// The relaunch keeps the cause its process's death left pending (failLaunch).
		{name: "a relaunch after its process died", start: work, died: true, answer: refused, retry: credentialHoldRetry, fails: CauseDied},
		{name: "an operator's spawn held again after a charged failure", failedBetween: true, answer: refused, retry: credentialHoldRetry,
			fails: failureCause(runtime.OutcomeLaunchFailed)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.m.deps.RecordStartFailure = func(context.Context, claim.Token, StartObligation, uint64, string) (bool, error) { return true, nil }
			h.specs.err = tc.answer
			from := h.clock.Now()
			if err := h.handle(RequestSpawn{Claim: testToken, Start: tc.start}); err != nil {
				t.Fatalf("spawn whose GitHub token is held or waits = %v, want no error: the launch is held", err)
			}
			switch {
			case tc.died:
				h.advance(40 * time.Minute)
				h.specs.err = nil
				h.advance(credentialHoldRetry)
				h.reach(StateIdle)
				h.advance(30 * time.Minute)
				h.specs.err = tc.answer
				from = h.clock.Now()
				h.observe(runtime.Gone)
			case tc.failedBetween:
				// The charged try and the try after it run in one decision, so the runtime's
				// script answers both: the start fails, and the try after it is held again.
				h.advance(50 * time.Minute)
				h.specs.err = nil
				held := []fake.SpawnResult{{Err: errBoom}}
				for range 70 {
					held = append(held, fake.SpawnResult{Err: tc.answer})
				}
				h.rt.ScriptSpawn(held...)
				from = h.clock.Now()
				h.advance(credentialHoldRetry)
			}
			first, charged := h.claim().LastStartFailureAt, h.claim().Budgets.LaunchFailures
			if c := h.claim(); c.State != StateLaunching || first.Before(from) || !strings.Contains(c.LastStartFailure, tc.answer.Error()) {
				t.Fatalf("the claim is %s with start failure %q at %s, want launching, held or waiting on its GitHub token since %s", c.State, c.LastStartFailure, first, from)
			}
			next := first.Add(tc.retry)
			for next.Before(first.Add(credentialWaitBound)) {
				h.advance(next.Sub(h.clock.Now()))
				if c := h.claim(); c.State != StateLaunching || !c.LastStartFailureAt.Equal(next) || c.Budgets.LaunchFailures != charged {
					t.Fatalf("%s after the first hold: the claim is %s, last tried at %s, with %d failed launches, want launching, tried then, charged nothing more than %d",
						next.Sub(first), c.State, c.LastStartFailureAt, c.Budgets.LaunchFailures, charged)
				}
				next = next.Add(tc.retry)
			}
			h.advance(next.Sub(h.clock.Now()) - time.Millisecond)
			h.wantState(StateLaunching)
			h.advance(time.Millisecond)
			c := h.claim()
			if tc.fails == "" {
				if c.State != StateLaunching || c.Budgets.LaunchFailures != 0 {
					t.Fatalf("the claim of a start's work is %s with budgets %+v past the bound, want still held, charged nothing", c.State, c.Budgets)
				}
				return
			}
			if c.State != StateFailed || c.FailureCause != tc.fails || !strings.Contains(c.Failure, tc.answer.Error()) {
				t.Fatalf("the claim is %s (%s, %q) at the first try %s after its first hold or wait, want failed as %s with GitHub's answer",
					c.State, c.FailureCause, c.Failure, next.Sub(first), tc.fails)
			}
		})
	}
}

// The hour a launch with no start's obligation waits on its GitHub token starts at its first hold
// or wait, not when the launch was raised: a spec that waited for what it reads (ErrLaunchWaits)
// for more than an hour charges nothing and spends none of that hour, and a spec wait between two
// waits on the token does not start the hour again.
func TestASpecThatWaitedAnHourStillWaitsAnHourOnItsGitHubToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const limit = "you have exceeded a secondary rate limit"
	specWaits := errors.Join(errors.New("the store's copy of the plan has not caught up"), ErrLaunchWaits)
	tokenWaits := fmt.Errorf("mint the implement App token for acme: %w", &runtime.CredentialWaits{Err: errors.New(limit), RetryAfter: 10 * time.Minute})
	h.specs.err = specWaits
	if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, ErrLaunchWaits) {
		t.Fatalf("spawn whose spec waits = %v, want the spec's wait", err)
	}
	raised := h.claim().StartOwedSince
	for h.clock.Now().Before(raised.Add(credentialWaitBound + time.Minute)) {
		h.advance(testProbe)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})

	h.specs.err = tokenWaits
	h.advance(testProbe)
	first := h.claim().LastStartFailureAt
	if c := h.claim(); c.State != StateLaunching || !strings.Contains(c.LastStartFailure, limit) {
		t.Fatalf("the claim is %s (%s, %q) at its first wait on its GitHub token, %s after its launch was raised, want launching, waiting",
			c.State, c.FailureCause, c.Failure, first.Sub(raised))
	}
	// The try GitHub's wait asked for meets the spec's wait again, and the try after it GitHub's
	// rate limit, whose wait then sets every later try.
	h.specs.err = specWaits
	h.advance(10 * time.Minute)
	if c := h.claim(); c.State != StateLaunching || !strings.Contains(c.LastStartFailure, "has not caught up") {
		t.Fatalf("the claim is %s with start failure %q 10 minutes after its first wait on its GitHub token, want launching, waiting on its spec", c.State, c.LastStartFailure)
	}
	h.specs.err = tokenWaits
	h.advance(testProbe)
	next := h.claim().LastStartFailureAt.Add(10 * time.Minute)
	for next.Before(first.Add(credentialWaitBound)) {
		h.advance(next.Sub(h.clock.Now()))
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		next = next.Add(10 * time.Minute)
	}
	h.advance(next.Sub(h.clock.Now()) - time.Millisecond)
	h.wantState(StateLaunching)
	h.advance(time.Millisecond)
	if c := h.claim(); c.State != StateFailed || c.FailureCause != failureCause(runtime.OutcomeLaunchFailed) || !strings.Contains(c.Failure, limit) {
		t.Fatalf("the claim is %s (%s, %q) at the first try %s after its first wait on its GitHub token, want failed as launch_refused with GitHub's answer",
			c.State, c.FailureCause, c.Failure, next.Sub(first))
	}
}

func TestAResumeTheRuntimeRefusesIsALaunchFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.ScriptResume(fake.SpawnResult{Err: errBoom})

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 2})
	h.wantCalls("Resume", 2)
}

// Three acknowledged prompts that start no turn — each retried at the next sweep — retire the
// pane and relaunch the same session; the second time the budget runs out, the retirement is
// terminal.
func TestPromptFailuresRetireAndRelaunchThenFail(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	retiring := h.locator()
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.wantBudgets(Budgets{PromptFailures: 2})
	h.wantPrompts(3)

	h.advance(testRPC)

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != retiring {
		t.Errorf("suspended %+v, want the pane that took the prompts", suspend.Locator)
	}
	resume := h.wantCalls("Resume", 1)[0]
	if resume.Previous == nil || *resume.Previous != retiring || resume.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("relaunched %+v after %+v, want the same session after the retired pane", resume.Spec, resume.Previous)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{PromptRetires: 1})
	if queued := h.pending(); queued.Task != "the task" || !queued.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v, want the task still queued", queued)
	}

	h.relaunched()
	sent := h.wantPrompts(4)[3]
	if sent.DeliveryID != h.pending().ID {
		t.Errorf("sent %+v after the relaunch, want the queued delivery", sent)
	}
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)

	h.wantState(StateFailed)
	h.wantBudgets(Budgets{PromptFailures: 3, PromptRetires: 2})
	h.wantCalls("Suspend", 2)
	h.wantCalls("Resume", 1)
	if h.pending().Task != "the task" {
		t.Errorf("pending %+v, want the undelivered task kept on the failed claim", h.pending())
	}
}

// A retirement whose suspension fails charges nothing; the delivery goes out again under its id at
// the next sweep, and the next failure retries the retirement.
func TestASuspendThatFailsAtThePromptLimitChargesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.rt.FailSuspend(errBoom)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.advance(testRPC)
	h.observe(runtime.Alive)

	h.advance(testRPC)

	h.wantCalls("Suspend", 1)
	h.wantBudgets(Budgets{PromptFailures: 2})
	h.wantState(StateReady)
	if lines := h.logs.lines("suspend"); len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), errBoom.Error()) {
		t.Errorf("logged %v, want the failed suspension named", lines)
	}
	h.observe(runtime.Alive)
	h.wantPrompts(4)

	h.rt.FailSuspend(nil)
	h.advance(testRPC)
	h.wantCalls("Suspend", 2)
	h.wantBudgets(Budgets{PromptRetires: 1})
	h.wantState(StateLaunching)
}

func TestAStartedTurnResetsBothPromptBudgets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	for range 2 {
		h.advance(testRPC)
		h.observe(runtime.Alive)
	}
	h.advance(testRPC)
	h.relaunched()
	h.advance(testRPC)
	h.observe(runtime.Alive)
	h.wantBudgets(Budgets{PromptFailures: 1, PromptRetires: 1})

	h.must(StreamTurnStart{Claim: testToken})

	h.wantBudgets(Budgets{})
	if got := h.store.load(testToken).Budgets; got != (Budgets{}) {
		t.Errorf("stored budgets %+v, want the reset persisted", got)
	}
}

func TestEveryLimitAndTimeoutIsAConstructorParameter(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.deps.Limits = Limits{LaunchFailures: 1, PromptFailures: 1, PromptRetires: 1}
	h.deps.Timeouts = Timeouts{Boot: 7 * testBoot, RegistrationIntervals: 1, RPC: 2 * testRPC, Probe: testProbe, Stop: testStop, LaunchBackoff: testLaunchBackoff}
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})

	h.advance(testRPC)
	h.wantBudgets(Budgets{})
	h.advance(testRPC)

	h.wantState(StateFailed)
	h.wantBudgets(Budgets{PromptFailures: 1, PromptRetires: 1})
	h.wantCalls("Suspend", 1)
}

func TestAMachineRefusesLimitsOrTimeoutsThatCannotWork(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*Deps){
		"LaunchFailures":        func(d *Deps) { d.Limits.LaunchFailures = 0 },
		"PromptFailures":        func(d *Deps) { d.Limits.PromptFailures = 0 },
		"PromptRetires":         func(d *Deps) { d.Limits.PromptRetires = 0 },
		"Boot":                  func(d *Deps) { d.Timeouts.Boot = 0 },
		"RegistrationIntervals": func(d *Deps) { d.Timeouts.RegistrationIntervals = 0 },
		"RPC":                   func(d *Deps) { d.Timeouts.RPC = 0 },
		"Probe":                 func(d *Deps) { d.Timeouts.Probe = 0 },
		"Stop":                  func(d *Deps) { d.Timeouts.Stop = 0 },
		"LaunchBackoff":         func(d *Deps) { d.Timeouts.LaunchBackoff = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			h := newBareHarness(t)
			mutate(&h.deps)
			if _, err := NewMachine(h.ctx, h.deps, queuedClaim()); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("new machine with %s zero returned %v, want a refusal naming it", name, err)
			}
		})
	}
}

// A failed claim stays failed until someone decides otherwise: the architect's retry of a held
// phase decides it for a worker, and the operator's retry for an architect, which a later start
// the daemon writes for it also relaunches (a child's next phase start, a re-admission of its
// tree), and for a phase worker whose own retries do not reach it. Each relaunches the same
// session with fresh budgets, or a new one once Machine.forgetSession has dropped it. The
// architect's retry reaches the claim as the workflow's start (RequestRetry), which leaves the
// hour of the claim's failed launches (Claim.LaunchFailureTimes), so it comes after that hour.
func TestRetryRelaunchesAFailedClaimOnItsSessionWithFreshBudgets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		claim Claim
		retry Event
	}{
		{"the architect's retry of a worker", queuedClaim(), RequestRetry{Claim: testToken}},
		{"the operator's retry of an architect", rootClaim(), RequestAskedRetry{Claim: rootToken, By: SuspendedByOperator}},
		{"the operator's retry of a phase worker", queuedClaim(), RequestAskedRetry{Claim: testToken, By: SuspendedByOperator}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, tc.claim)
			h.reach(StateReady)
			for range 3 {
				h.observe(runtime.Gone)
			}
			h.wantState(StateFailed)
			if _, workflow := tc.retry.(RequestRetry); workflow {
				h.advance(time.Hour)
			}
			resumes := len(h.calls("Resume"))

			h.must(tc.retry)

			h.wantState(StateLaunching)
			h.wantBudgets(Budgets{})
			calls := h.wantCalls("Resume", resumes+1)
			if got := calls[len(calls)-1].Spec.ResumeSessionFile; got != sessionFile {
				t.Errorf("retry resumed session file %q, want the claim's %q", got, sessionFile)
			}
			h.relaunched()
			h.wantState(StateReady)
		})
	}
}

// The operator's retry is no route to the daemon's controller, which its keeper retries, so the
// operator's retry of it is refused, naming that keeper, and changes nothing. The controller here
// failed an hour before the retry, so its launches did not fail launch_failure_limit times within
// the hour, which would admit the operator's retry (TestALaunchThatFailsPastTheLimitWaitsOutTheWindow).
func TestTheOperatorsRetryOfTheControllerIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, names string
		claim       Claim
	}{
		{"the controller", "the daemon's controller keeper retries the controller", controllerClaim()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, tc.claim)
			h.reach(StateReady)
			for range 3 {
				h.observe(runtime.Gone)
			}
			h.wantState(StateFailed)
			h.advance(time.Hour)
			before, calls, puts := h.claim(), len(h.rt.Calls()), len(h.store.history())

			err := h.handle(RequestAskedRetry{Claim: tc.claim.Token, By: SuspendedByOperator})

			var refused *RefusedError
			if !errors.As(err, &refused) || !errors.Is(err, ErrRetryNotTheController) || refused.State != StateFailed ||
				!strings.Contains(err.Error(), tc.names) {
				t.Fatalf("the operator's retry of %s returned %v, want the controller refusal naming %q", tc.name, err, tc.names)
			}
			if after := h.claim(); after.State != before.State || after.Budgets != before.Budgets || after.Generation != before.Generation {
				t.Errorf("the refused retry moved the claim: %+v -> %+v", before, after)
			}
			if got := h.rt.Calls()[calls:]; len(got) != 0 {
				t.Errorf("the refused retry asked the runtime %+v", got)
			}
			if got := len(h.store.history()); got != puts {
				t.Errorf("the refused retry wrote the claim %d times", got-puts)
			}
		})
	}
}

// A retry that keeps the recorded session relaunches it, so it hands the runtime the process the
// claim last ran to wait out — the one its own exit released, or the one it failed on — rather
// than open a second agent on the session while the first may still be going. The retry is the
// workflow's start (RequestRetry), which leaves the hour of the claim's failed launches
// (Claim.LaunchFailureTimes), so it comes after that hour.
func TestRetryWaitsOutTheProcessTheClaimLastRan(t *testing.T) {
	t.Parallel()
	wantRetryWaitsOut := func(t *testing.T, h *harness, last runtime.Locator) {
		t.Helper()
		h.advance(time.Hour)
		resumes := len(h.calls("Resume"))
		h.must(RequestRetry{Claim: testToken})
		calls := h.wantCalls("Resume", resumes+1)
		if prev := calls[len(calls)-1].Previous; prev == nil || *prev != last {
			t.Errorf("retry resumed waiting out %+v, want the process the claim last ran %+v", prev, last)
		}
	}
	t.Run("retired by its exit", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		last := h.locator()
		h.must(RequestExit{Claim: testToken, Generation: h.generation(), Session: session, Reason: "phase complete"})
		h.wantState(StateRetired)
		wantRetryWaitsOut(t, h, last)
	})
	t.Run("failed with its suspension refused", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateIdle)
		h.rt.FailSuspend(errBoom)
		h.observe(runtime.Gone)
		h.observe(runtime.Gone)
		last := h.locator()
		h.observe(runtime.Gone)
		h.wantState(StateFailed)
		wantRetryWaitsOut(t, h, last)
	})
	t.Run("failed when prompt retirements ran out", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "the task"})
		for range 2 {
			h.advance(testRPC)
			h.observe(runtime.Alive)
		}
		h.advance(testRPC)
		h.relaunched()
		last := h.locator()
		for range 2 {
			h.advance(testRPC)
			h.observe(runtime.Alive)
		}
		h.advance(testRPC)
		h.wantState(StateFailed)
		wantRetryWaitsOut(t, h, last)
	})
	t.Run("failed when a registration deadline spent the launches", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.observe(runtime.Gone)
		h.advance(deadline)
		last := h.locator()
		h.advance(deadline)
		h.wantState(StateFailed)
		wantRetryWaitsOut(t, h, last)
	})
}
