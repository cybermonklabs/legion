package supervise

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const testCompactInstructions = "Write the summary as text."

// minutes away. ladderSends is how many publishes of the task the listener has had by then. set,
// when it is given, changes the dependencies before the machine is built, as workingClaim's own
// does.
const ladderSends = providerErrorRunTold

func ladderStuck(t *testing.T, notices *int, set ...func(*Deps)) *harness {
	t.Helper()
	h := workingClaim(t, append([]func(*Deps){func(d *Deps) {
		d.ProviderErrorRunReached = func(Claim, string) { *notices++ }
	}}, set...)...)
	for turn := range providerErrorRunTold {
		h.errorTurn(RequestTurnOutcome{Message: "overloaded_error", HTTPStatus: 529})
		if turn+1 < providerErrorRunTold {
			h.climbs(turn+1, promptRetryDelay(turn+1))
		}
	}
	if got := h.claim().ProviderErrorRun; got != providerErrorRunTold {
		t.Fatalf("the run of provider errors is %d, want the %d at which it is handed on", got, providerErrorRunTold)
	}
	if *notices != 1 {
		t.Fatalf("the run was handed on %d times, want once", *notices)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s, want it idle between the ladder's sends", got)
	}
	h.wantPrompts(ladderSends)
	return h
}

func TestACompactionStartsTheRunOfProviderErrorsAgainSoItIsHandedOnASecondTime(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	sent := ladderSends

	if err := h.m.Compact(h.ctx, testCompactInstructions); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if got := h.claim().ProviderErrorRun; got != 0 {
		t.Fatalf("the run of provider errors is %d after the compaction, want 0", got)
	}
	if got := h.store.load(h.token).ProviderErrorRun; got != 0 {
		t.Fatalf("the stored run of provider errors is %d after the compaction, want 0", got)
	}
	if got := h.claim().Session; got != session {
		t.Fatalf("the compacted claim records session %q, want the session it had, %q", got, session)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the compacted claim is %s, want idle again", got)
	}
	h.wantPrompts(sent + 1)
	h.must(StreamTurnStart{Claim: h.token})
	h.take()

	for turn := range providerErrorRunTold {
		h.errorTurn(RequestTurnOutcome{Message: "overloaded_error", HTTPStatus: 529})
		if turn+1 < providerErrorRunTold {
			h.climbs(sent+1+turn, promptRetryMax)
		}
	}

	if notices != 2 {
		t.Fatalf("the runs were handed on %d times, want 2: once for each of the two runs that reached %d", notices, providerErrorRunTold)
	}
}

func TestACompactionThatWasRefusedKeepsTheRunOfProviderErrors(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	sent := ladderSends
	h.conn.RefuseCompact("Nothing to hand off (already compacted)")

	err := h.m.Compact(h.ctx, testCompactInstructions)

	if reason := runtimeRefusalReason(err); reason != "Nothing to hand off (already compacted)" {
		t.Fatalf("compact answered %v, want Oh My Pi's own refusal", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.claim().ProviderErrorRun; got != providerErrorRunTold {
		t.Errorf("the run of provider errors is %d, want the %d it carried: nothing was compacted", got, providerErrorRunTold)
	}
	if got := h.state(); got != StateIdle {
		t.Errorf("the claim is %s, want idle again", got)
	}
	h.wantPrompts(sent + 1)
}

func runtimeRefusalReason(err error) string {
	var refusal interface{ RefusalReason() string }
	if errors.As(err, &refusal) {
		return refusal.RefusalReason()
	}
	return ""
}

// A claim being compacted is working, and unlike a claim in a turn it is published nothing: a
// newer task waits rather than being published into the compaction, a second compaction is
// refused, and the end of the compaction is what publishes the task.
func TestAClaimBeingCompactedIsPublishedNothingUntilTheCompactionEnds(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	sent := ladderSends
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.must(RequestDeliver{Claim: h.token, Task: "A newer task.", ID: "newer"})
	second := h.m.Handle(h.ctx, RequestCompact{Claim: h.token})

	var refused *RefusedError
	if !errors.As(second, &refused) {
		t.Fatalf("a second compaction answered %v, want a refusal", second)
	}
	h.wantPrompts(sent)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s after the compaction, want idle", got)
	}
	prompts := h.wantPrompts(sent + 1)
	if prompts[sent].DeliveryID != "newer" {
		t.Fatalf("the send after the compaction carried %q, want the newer task", prompts[sent].DeliveryID)
	}
}

func waitForCompacting(t *testing.T, h *harness) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if c := h.m.View().Claim; c.Compacting && c.State == StateWorking && h.conn.CompactsHeld() > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the claim never reported itself being compacted with the compaction held at its connection")
}

func compactOverAnOwedTake(t *testing.T, h *harness, before func()) error {
	t.Helper()
	release := h.conn.HoldCompact()
	h.store.fail("PutClaim", brokenConnection())
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)
	h.m.mu.Lock()
	owed := h.m.owedWrite != nil
	h.m.mu.Unlock()
	if !owed {
		t.Fatal("the take whose write failed with a broken connection left no write owed")
	}
	if before != nil {
		before()
	}
	h.store.fail("PutClaim", nil)
	release()
	return testwait.Receive(t, "the compaction's answer", compacted)
}

func TestATurnThatEndsDuringACompactionLeavesTheClaimWorking(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	sent := ladderSends
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.must(StreamTurnEnd{Claim: h.token})

	if got := h.state(); got != StateWorking {
		t.Fatalf("the claim is %s after a turn ended under the compaction, want it still working", got)
	}
	h.wantPrompts(sent)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(sent + 1)
}

func TestACompactionWithNoInstructionsIsRefusedBeforeAnythingIsSent(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)

	err := h.m.Compact(h.ctx, "  ")

	if !errors.Is(err, ErrCompactInstructions) {
		t.Fatalf("compact with no instructions answered %v, want ErrCompactInstructions", err)
	}
	if got := len(h.conn.Compactions()); got != 0 {
		t.Fatalf("Oh My Pi was asked for %d compactions, want none", got)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s, want it left idle", got)
	}
}

// A turn Oh My Pi starts as the compaction ends — an Envoy card's that the session took while it
// was being compacted — leaves the claim working for that turn. Idling it there would leave the
// daemon reading the agent as free while it works, and that turn's own end would then arrive at
// an idle claim, where it means nothing. That end gives the claim back and publishes the owed task.
func TestATurnThatStartsDuringACompactionKeepsTheClaimWorkingUntilItEnds(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	owed := h.pending().ID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.must(StreamTurnStart{Claim: h.token})

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.state(); got != StateWorking {
		t.Fatalf("the claim is %s while its agent runs a turn that started under the compaction, want it working", got)
	}
	h.wantPrompts(ladderSends)

	h.must(StreamTurnEnd{Claim: h.token})

	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s after that turn ended, want idle", got)
	}
	prompts := h.wantPrompts(ladderSends + 1)
	if prompts[ladderSends].DeliveryID != owed {
		t.Fatalf("the send after the turn carried %q, want the owed task %q", prompts[ladderSends].DeliveryID, owed)
	}
}

func TestACompactionGivesBackAReadyClaimReady(t *testing.T) {
	t.Parallel()
	t.Run("refused", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)
		h.store.fail("PutClaim", checkRefusal())

		refused := h.m.Compact(h.ctx, testCompactInstructions)

		if refused == nil {
			t.Fatal("a compaction the store refused the take of answered no error")
		}
		if got := h.state(); got != StateReady {
			t.Fatalf("the claim is %s after the take was rolled back, want the ready it was", got)
		}
		if got := len(h.conn.Compactions()); got != 0 {
			t.Fatalf("Oh My Pi was asked for %d compactions, want none: the claim was never taken", got)
		}
		h.store.fail("PutClaim", nil)
		h.advance(testProbe)

		if err := h.m.Compact(h.ctx, testCompactInstructions); err != nil {
			t.Fatalf("compact: %v", err)
		}

		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if got := h.state(); got != StateReady {
			t.Fatalf("the compacted claim is %s, want the ready it was: no turn of it has ended", got)
		}
		if got := h.store.load(h.token).State; got != StateReady {
			t.Fatalf("the stored claim is %s, want ready", got)
		}
	})
	t.Run("owed", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateReady)

		if err := compactOverAnOwedTake(t, h, nil); err != nil {
			t.Fatalf("a compaction whose take was owed answered %v, want it run", err)
		}

		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if got := len(h.conn.Compactions()); got != 1 {
			t.Fatalf("Oh My Pi was asked for %d compactions, want the one the owed take asked for", got)
		}
		if got := h.state(); got != StateReady {
			t.Fatalf("the compacted claim is %s, want the ready it was: no turn of it has ended", got)
		}
		if got := h.store.load(h.token).State; got != StateReady {
			t.Fatalf("the stored claim is %s, want ready", got)
		}
	})
}

func TestACompactionTheStoreWouldNotTakeSaysNothingWasAsked(t *testing.T) {
	t.Parallel()
	t.Run("refused", func(t *testing.T) {
		notices := 0
		h := ladderStuck(t, &notices)
		h.store.fail("PutClaim", checkRefusal())

		err := h.m.Compact(h.ctx, testCompactInstructions)

		if !errors.Is(err, ErrCompactNotTaken) {
			t.Fatalf("a compaction the store refused answered %v, want ErrCompactNotTaken", err)
		}
		if got := len(h.conn.Compactions()); got != 0 {
			t.Fatalf("Oh My Pi was asked for %d compactions, want none", got)
		}
		h.wantPrompts(ladderSends)
	})
	t.Run("owed", func(t *testing.T) {
		notices := 0
		h := ladderStuck(t, &notices)

		if err := compactOverAnOwedTake(t, h, nil); err != nil {
			t.Fatalf("a compaction whose take was owed answered %v, want it run", err)
		}

		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if got := len(h.conn.Compactions()); got != 1 {
			t.Fatalf("Oh My Pi was asked for %d compactions, want the one the owed take asked for", got)
		}
		h.wantPrompts(ladderSends + 1)
	})
}

func TestACompactionTheStoreWouldNotTakeLeavesTheCutOffTurnOpen(t *testing.T) {
	t.Parallel()
	openTurn := func(t *testing.T) (*harness, Claim) {
		h := newHarness(t)
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: h.token})
		h.observeDisplaced(runtime.Gone)
		h.relaunched()
		before := h.claim()
		if !before.LastTurnStart.After(before.LastTurnEnd) {
			t.Fatalf("the relaunched claim's turn started %s and the last ended %s, want the cut-off turn still open", before.LastTurnStart, before.LastTurnEnd)
		}
		h.advance(time.Minute)
		return h, before
	}
	t.Run("refused", func(t *testing.T) {
		h, before := openTurn(t)
		h.store.fail("PutClaim", checkRefusal())

		if err := h.m.Compact(h.ctx, testCompactInstructions); !errors.Is(err, ErrCompactNotTaken) {
			t.Fatalf("a compaction the store refused answered %v, want ErrCompactNotTaken", err)
		}

		h.store.fail("PutClaim", nil)
		for where, got := range map[string]Claim{"the machine": h.claim(), "the store": h.store.load(h.token)} {
			if got.State != before.State || !got.LastTurnEnd.Equal(before.LastTurnEnd) {
				t.Errorf("%s reads the claim %s with its last turn ended %s, want %s and %s as the compaction found them",
					where, got.State, got.LastTurnEnd, before.State, before.LastTurnEnd)
			}
		}
	})
	t.Run("owed", func(t *testing.T) {
		h, before := openTurn(t)

		err := compactOverAnOwedTake(t, h, func() {
			if got := h.claim(); got.State != StateWorking || !got.LastTurnEnd.Equal(h.clock.Now()) {
				t.Errorf("the machine reads the claim %s with its last turn ended %s, want working with the end the take dated, %s",
					got.State, got.LastTurnEnd, h.clock.Now())
			}
			if got := h.store.load(h.token); got.State != before.State || !got.LastTurnEnd.Equal(before.LastTurnEnd) {
				t.Errorf("the store reads the claim %s with its last turn ended %s, want %s and %s: the take's write is owed",
					got.State, got.LastTurnEnd, before.State, before.LastTurnEnd)
			}
		})
		if err != nil {
			t.Fatalf("a compaction whose take was owed answered %v, want it run", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		if got := h.store.load(h.token); got.LastTurnEnd.Before(before.LastTurnStart) {
			t.Errorf("the store reads the last turn ended %s, before the turn the take closed began at %s", got.LastTurnEnd, before.LastTurnStart)
		}
	})
}

func TestACompactionWhoseShimIsNotConnectedSaysNothingWasAsked(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.conns.Remove(h.token)

	err := h.m.Compact(h.ctx, testCompactInstructions)

	if !errors.Is(err, ErrCompactNotTaken) {
		t.Fatalf("a compaction with no shim connected answered %v, want ErrCompactNotTaken", err)
	}
	var refused *RefusedError
	if errors.As(err, &refused) {
		t.Fatalf("the answer is the refusal %+v; the state takes a compaction, so no refusal of it says what went wrong", refused)
	}
	if got := len(h.conn.Compactions()); got != 0 {
		t.Fatalf("Oh My Pi was asked for %d compactions, want none", got)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s, want the idle it was", got)
	}
	h.wantPrompts(ladderSends)
}

func TestACompactionWhoseEndTheStoreWouldNotWriteSaysTheClaimWasNotGivenBack(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.store.fail("PutClaim", errors.New("the store is down"))
	release()

	err := testwait.Receive(t, "the compaction's answer", compacted)
	if !errors.Is(err, ErrCompactNotEnded) {
		t.Fatalf("a compaction whose end the store would not write answered %v, want ErrCompactNotEnded", err)
	}
	if got := len(h.conn.Compactions()); got != 1 {
		t.Fatalf("Oh My Pi was asked for %d compactions, want the one that ran", got)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends)
	if got := h.store.load(h.token).State; got != StateWorking {
		t.Fatalf("the stored claim is %s, want the working the take wrote: the end was never written", got)
	}
}

func TestACompactionWhoseClaimLosesItsProcessLeavesTheOwedTaskToTheRelaunch(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	owed := h.pending().ID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.observe(runtime.Gone)
	release()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose claim lost its process answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends)

	h.relaunched()

	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(ladderSends + 1)
	if prompts[ladderSends].DeliveryID != owed {
		t.Fatalf("the relaunched claim was sent %q, want the task it owed, %q", prompts[ladderSends].DeliveryID, owed)
	}
}

func TestACompactionWhoseRelaunchWaitsItsTurnLeavesTheOwedTaskToThatTurn(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, pacedDeps(wakeRate))
	owed := h.pending().ID
	dead := h.locator()
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	queueAhead(h, 1)
	h.observe(runtime.Gone)
	waiting := h.wantWaitingWake(WakeLaunch)
	release()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose claim's relaunch waits its turn answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateWorking)
	if got := h.claim().Locator; got == nil || *got != dead {
		t.Fatalf("the claim records %+v, want the dead process the park kept, %+v", got, dead)
	}
	h.wantWakeDueAt(waiting)
	h.wantPrompts(ladderSends)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}

	h.advance(waiting.At.Sub(h.clock.Now()))
	h.relaunched()

	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(ladderSends + 1)
	if prompts[ladderSends].DeliveryID != owed {
		t.Fatalf("the claim the wake's turn relaunched was sent %q, want the task it owed, %q", prompts[ladderSends].DeliveryID, owed)
	}
}

func TestAParkedRelaunchRefusedAtItsTurnRecordsThatItsProcessIsGone(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, pacedDeps(wakeRate))
	dead := h.locator()
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)
	queueAhead(h, 1)
	h.observe(runtime.Gone)
	waiting := h.wantWaitingWake(WakeLaunch)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose claim's relaunch waits its turn answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateWorking)
	view := h.m.View()
	if view.WakeWaiting != nil {
		t.Fatalf("the claim names wake %+v, want none: the turn ran and its launch was refused", view.WakeWaiting)
	}
	if view.Compacting || view.SuspensionHeld {
		t.Fatalf("the claim reports Compacting %v and a suspension held %v, want neither", view.Compacting, view.SuspensionHeld)
	}
	if !view.ProcessGone {
		t.Fatal("the claim reports nothing of its process, want the gone verdict that raised the refused relaunch")
	}
	if got := view.Locator; got == nil || *got != dead {
		t.Fatalf("the claim records %+v, want the dead process the refusal kept, %+v", got, dead)
	}
}

// working rather than given back idle. The clears of the dropped compaction at a turn's start and
// end change nothing here (turnStarted, turnStartedWhileBusy, turnEnded): no turn runs.
func TestACompactionAFalseDeathDroppedGivesTheClaimBackAtTheRunningVerdict(t *testing.T) {
	t.Parallel()
	verdicts := []struct {
		name string
		find func(t *testing.T, h *harness, waiting WakeWaiting, kept runtime.Locator)
	}{
		{"the runtime's report while the relaunch waits", func(t *testing.T, h *harness, _ WakeWaiting, _ runtime.Locator) {
			h.observe(runtime.Alive)
			if got := h.m.View().WakeWaiting; got != nil {
				t.Fatalf("premise: the claim names wake %+v after the report found its process running, want none: the report drops the death's relaunch", got)
			}
		}},
		{"a door's read after a refused relaunch", func(t *testing.T, h *harness, waiting WakeWaiting, kept runtime.Locator) {
			refuseParkedRelaunch(t, h, waiting, kept)
			readRunning(t, h)
		}},
	}
	for _, end := range []struct {
		name  string
		after bool
	}{
		{"the end after the running verdict", true},
		{"the end before the running verdict", false},
	} {
		for _, verdict := range verdicts {
			t.Run(end.name+", "+verdict.name, func(t *testing.T) {
				notices := 0
				h := ladderStuck(t, &notices, pacedDeps(wakeRate))
				owed := h.pending().ID
				release, compacted := h.compactHeld()
				kept, generation, started := h.locator(), h.generation(), h.starts(h.token)

				queueAhead(h, 1)
				h.observe(runtime.Gone)
				waiting := h.wantWaitingWake(WakeLaunch)
				if got := h.claim(); got.State != StateWorking || got.Locator == nil || *got.Locator != kept {
					t.Fatalf("premise: after the gone report the claim is %s over %+v, want it working over the process the park kept, %+v",
						got.State, got.Locator, kept)
				}
				h.wantPrompts(ladderSends)

				if !end.after {
					release()
					if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
						t.Fatalf("premise: the compaction that ended before the running verdict answered %v, want ErrCompactProcessGone", err)
					}
					testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				}
				verdict.find(t, h, waiting, kept)
				if end.after {
					release()
					if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
						t.Errorf("the compaction that ended after the running verdict answered %v, want nil: it ran over a live session", err)
					}
				}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

				if got := h.state(); got != StateIdle {
					t.Errorf("the claim is %s, want it given back idle, as the compaction found it", got)
				}
				if got := h.claim().Locator; got == nil || *got != kept {
					t.Errorf("the claim records %+v, want the process the running verdict found, %+v", got, kept)
				}
				if got := h.generation(); got != generation {
					t.Errorf("the claim is at generation %d, want %d: nothing relaunched it", got, generation)
				}
				if got := h.starts(h.token); got != started {
					t.Errorf("the runtime was asked to start the claim %d times, want the %d before the gone report", got, started)
				}
				if prompts := h.prompts(); len(prompts) != ladderSends+1 {
					t.Errorf("prompts sent = %d, want %d: the task the claim owes sent once more", len(prompts), ladderSends+1)
				} else if got := prompts[ladderSends].DeliveryID; got != owed {
					t.Errorf("the claim given back was sent %q, want the task it owed, %q", got, owed)
				}
			})
		}
	}
}

func TestACompactionEndKeptOverAStaleAddressWaitsForTheRelaunchsReady(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, pacedDeps(wakeRate))
	owed := h.pending().ID
	release, compacted := h.compactHeld()

	queueAhead(h, 1)
	h.observe(runtime.Gone)
	h.wantWaitingWake(WakeLaunch)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("premise: the compaction that ended while its process was taken for dead answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends)

	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends)
	if got := h.state(); got != StateWorking {
		t.Fatalf("the claim is %s after the stale address report, want it working until the relaunch lets its process go", got)
	}

	h.advance(waiting.At.Sub(h.clock.Now()))
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends)
	h.ready()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(ladderSends + 1)
	if got := prompts[ladderSends].DeliveryID; got != owed {
		t.Errorf("the relaunched claim was sent %q at its ready, want the task it owed, %q", got, owed)
	}
}

func TestAStaleAddressReportRestoresAnUnendedCompactionAFalseDeathDroppedAndHoldsItsTaskForTheRelaunch(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, pacedDeps(wakeRate))
	owed := h.pending().ID
	release, compacted := h.compactHeld()

	queueAhead(h, 1)
	h.observe(runtime.Gone)
	h.wantWaitingWake(WakeLaunch)
	h.wantPrompts(ladderSends)

	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	if !h.m.View().Compacting {
		t.Error("after the stale address report the claim reports no compaction, want the one the false death dropped back in flight")
	}
	h.wantPrompts(ladderSends)

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Errorf("the compaction that ended after the stale address report answered %v, want nil: it ran over a live session", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateIdle)
	h.wantWakeDueAt(waiting)
	h.wantPrompts(ladderSends)

	h.advance(waiting.At.Sub(h.clock.Now()))
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends)
	h.ready()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(ladderSends + 1)
	if got := prompts[ladderSends].DeliveryID; got != owed {
		t.Errorf("the relaunched claim was sent %q at its ready, want the task it owed, %q", got, owed)
	}
}

func TestADoorsReadAtAStaleAddressLeavesTheCompactionAFalseDeathDroppedToTheRelaunch(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, pacedDeps(wakeRate))
	owed := h.pending().ID
	release, compacted := h.compactHeld()
	kept := h.locator()

	queueAhead(h, 1)
	h.observe(runtime.Gone)
	refuseParkedRelaunch(t, h, h.wantWaitingWake(WakeLaunch), kept)

	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.StaleAddress})
	if got := h.m.ReadProcess(h.ctx); got != ProcessRuns {
		t.Fatalf("premise: the read of the process at a stale address answered %q, want %q", got, ProcessRuns)
	}
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Errorf("the compaction that ended after a read at a stale address answered %v, want ErrCompactProcessGone: no relaunch followed the read", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.state(); got != StateWorking {
		t.Errorf("the claim is %s after the compaction's end, want it working until a relaunch lets its process go", got)
	}
	h.wantPrompts(ladderSends)

	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends)

	h.advance(waiting.At.Sub(h.clock.Now()))
	h.wantState(StateLaunching)
	h.connect()
	h.register()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends)
	h.ready()
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(ladderSends + 1)
	if got := prompts[ladderSends].DeliveryID; got != owed {
		t.Errorf("the relaunched claim was sent %q at its ready, want the task it owed, %q", got, owed)
	}
}

func refuseParkedRelaunch(t *testing.T, h *harness, waiting WakeWaiting, kept runtime.Locator) {
	t.Helper()
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store
	h.advance(waiting.At.Sub(h.clock.Now()))
	store.failing = false
	if view := h.m.View(); view.State != StateWorking || view.Locator == nil || *view.Locator != kept || view.WakeWaiting != nil {
		t.Fatalf("premise: after the refused relaunch the claim is %s over %+v naming wake %+v, want it working over %+v naming none",
			view.State, view.Locator, view.WakeWaiting, kept)
	}
}

func TestATurnThatEndsAfterAFalseDeathDuringACompactionLeavesTheRunningVerdictNoCompaction(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, pacedDeps(wakeRate))
	release, compacted := h.compactHeld()
	h.must(StreamTurnStart{Claim: h.token})

	queueAhead(h, 1)
	h.observe(runtime.Gone)
	h.wantWaitingWake(WakeLaunch)
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)

	h.observe(runtime.Alive)
	if view := h.m.View(); view.WakeWaiting != nil || view.Compacting {
		t.Errorf("after the running verdict the claim names wake %+v and reports Compacting %v, want no wake and no compaction: the turn's end cleared the dropped one",
			view.WakeWaiting, view.Compacting)
	}
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Errorf("the compaction's end answered %v, want ErrCompactProcessGone: the claim holds no compaction", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if view := h.m.View(); view.State != StateIdle || view.Compacting {
		t.Errorf("after the compaction's end the claim is %s and reports Compacting %v, want it idle and not compacting", view.State, view.Compacting)
	}
}

func TestARunningVerdictGivesTheClaimBackFromACompactionAFalseDeathDroppedThroughEveryRow(t *testing.T) {
	t.Parallel()
	verdicts := []struct {
		name string
		find func(t *testing.T, h *harness, waiting WakeWaiting, kept runtime.Locator) error
	}{
		{"the runtime's report while the relaunch waits", func(t *testing.T, h *harness, _ WakeWaiting, kept runtime.Locator) error {
			return h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: kept, Kind: runtime.Alive, At: h.clock.Now()}})
		}},
		{"a closed connection's probe", func(t *testing.T, h *harness, waiting WakeWaiting, kept runtime.Locator) error {
			refuseParkedRelaunch(t, h, waiting, kept)
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
			return h.handle(StreamClosed{Claim: h.token})
		}},
		{"an uncertain probe's retry", func(t *testing.T, h *harness, waiting WakeWaiting, kept runtime.Locator) error {
			refuseParkedRelaunch(t, h, waiting, kept)
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain}, fake.ProbeResult{Kind: runtime.Alive})
			if err := h.handle(StreamClosed{Claim: h.token}); err != nil {
				t.Fatalf("premise: the closed connection's uncertain probe answered %v", err)
			}
			if got := h.state(); got != StateWorking {
				t.Fatalf("premise: after the uncertain probe the claim is %s, want it still working", got)
			}
			h.advance(testProbe)
			if lines := h.logs.lines(errOutsideRow.Error()); len(lines) != 0 {
				return fmt.Errorf("the probe timer's decision logged %v", lines)
			}
			return nil
		}},
	}
	for _, back := range []ClaimState{StateReady, StateIdle} {
		for _, verdict := range verdicts {
			t.Run(string(back)+", "+verdict.name, func(t *testing.T) {
				h := pacedHarness(t, wakeRate)
				h.reach(back)
				release, compacted := h.compactHeld()
				h.must(RequestDeliver{Claim: h.token, Task: "A task handed over while the session is compacted.", ID: "handed"})
				owed, kept, generation := h.pending().ID, h.locator(), h.generation()

				h.observe(runtime.Gone)
				waiting := h.wantWaitingWake(WakeLaunch)
				release()
				if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
					t.Fatalf("premise: the compaction that ended while its process was taken for dead answered %v, want ErrCompactProcessGone", err)
				}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
				sent := len(h.prompts())

				if err := verdict.find(t, h, waiting, kept); err != nil {
					t.Fatalf("the running verdict answered %v, want nil: its row ends the claim %s", err, back)
				}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

				if view := h.m.View(); view.State != back || view.Compacting || view.Locator == nil || *view.Locator != kept {
					t.Errorf("the claim is %s over %+v reporting Compacting %v, want it given back %s over %+v, as the compaction found it",
						view.State, view.Locator, view.Compacting, back, kept)
				}
				if got := h.generation(); got != generation {
					t.Errorf("the claim is at generation %d, want %d: nothing relaunched it", got, generation)
				}
				if prompts := h.prompts()[sent:]; len(prompts) != 1 || prompts[0].DeliveryID != owed {
					t.Errorf("the claim given back was sent %+v, want one prompt of the task it was handed, %q", prompts, owed)
				}
			})
		}
	}
}

func TestACompactionWhoseDisplacedRelaunchWaitsItsTurnLeavesTheOwedTaskToThatTurn(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, pacedDeps(wakeRate))
	owed := h.pending().ID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	queueAhead(h, 1)
	h.observeDisplaced(runtime.Gone)
	waiting := h.wantWaitingWake(WakeLaunch)
	release()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose displaced claim's relaunch waits its turn answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if h.m.View().Claim.Compacting {
		t.Fatal("the claim still reports itself being compacted, want the compaction dropped with the process it ran over")
	}
	h.wantWakeDueAt(waiting)
	h.wantPrompts(ladderSends)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}

	h.advance(waiting.At.Sub(h.clock.Now()))
	h.relaunched()

	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(ladderSends + 1)
	if prompts[ladderSends].DeliveryID != owed {
		t.Fatalf("the claim the wake's turn relaunched was sent %q, want the task it owed, %q", prompts[ladderSends].DeliveryID, owed)
	}
}

func TestACompactionUnderAParkedRepointGivesTheClaimBackAndLeavesTheTaskToThatTurn(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, pacedDeps(wakeRate))
	owed := h.pending().ID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	queueAhead(h, 1)
	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	release()

	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("a compaction under a parked repoint answered %v, want the claim given back", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateIdle)
	if got := h.claim().ProviderErrorRun; got != 0 {
		t.Fatalf("the run of provider errors is %d after the compaction, want 0", got)
	}
	if got := h.store.load(h.token).ProviderErrorRun; got != 0 {
		t.Fatalf("the stored run of provider errors is %d after the compaction, want 0", got)
	}
	h.wantWakeDueAt(waiting)
	h.wantPrompts(ladderSends)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}

	h.advance(waiting.At.Sub(h.clock.Now()))
	h.relaunched()

	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	prompts := h.wantPrompts(ladderSends + 1)
	if prompts[ladderSends].DeliveryID != owed {
		t.Fatalf("the claim the wake's turn relaunched was sent %q, want the task it owed, %q", prompts[ladderSends].DeliveryID, owed)
	}
}

func TestACompactionAskedOverALaunchWaitingItsTurnIsNotTaken(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, pacedDeps(wakeRate))
	owed := h.pending().ID
	stale := h.locator()
	queueAhead(h, 1)
	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)

	err := h.m.Compact(h.ctx, testCompactInstructions)

	if !errors.Is(err, ErrCompactNotTaken) {
		t.Fatalf("a compaction asked over a launch waiting its turn answered %v, want ErrCompactNotTaken", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if asked := h.conn.Compactions(); len(asked) != 0 {
		t.Fatalf("Oh My Pi was asked %+v, want nothing: the claim was never taken", asked)
	}
	h.wantState(StateIdle)
	if got := h.store.load(h.token).State; got != StateIdle {
		t.Fatalf("the stored claim is %s, want the idle the request found", got)
	}
	if h.m.View().Claim.Compacting {
		t.Fatal("the claim reports itself being compacted, want no compaction: the take did not happen")
	}
	if got := h.claim().Locator; got == nil || *got != stale {
		t.Fatalf("the claim records %+v, want the process the parked launch replaces, %+v", got, stale)
	}
	h.wantWakeDueAt(waiting)
	h.wantPrompts(ladderSends)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}
	if got := h.claim().ProviderErrorRun; got != providerErrorRunTold {
		t.Fatalf("the run of provider errors is %d, want the %d it carried: nothing was compacted", got, providerErrorRunTold)
	}
}

func TestACompactionWhoseClaimItsDeathFailedGivesItBackNothing(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices, func(d *Deps) { d.Limits.LaunchFailures = 1 })
	owed := h.pending().ID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.observe(runtime.Gone)
	h.wantState(StateFailed)
	release()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose claim its death failed answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateFailed)
	if got := h.store.load(h.token).State; got != StateFailed {
		t.Fatalf("the stored claim is %s, want the failed its death left", got)
	}
	h.wantPrompts(ladderSends)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}
}

func TestACompactionAHeldSuspensionStoppedGivesTheClaimBackNothing(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	owed := h.pending().ID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	held := RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator is draining the daemon"}
	if err := h.handle(held); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the suspension answered %v, want it held for the compaction's end", err)
	}
	h.advance(testStop)
	h.wantState(StateSuspended)
	release()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction a held suspension's deadline stopped answered %v, want ErrCompactProcessGone", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateSuspended)
	if got := h.claim().SuspendedBy; got != SuspendedByOperator {
		t.Fatalf("the claim is suspended by %q, want the operator whose stop ended it", got)
	}
	h.wantPrompts(ladderSends)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}
}

func TestACompactionAHeldSuspensionEndsSaysTheClaimWasNotGivenBack(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	owed := h.pending().ID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	held := RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator is draining the daemon"}
	if err := h.handle(held); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the suspension answered %v, want it held for the compaction's end", err)
	}
	release()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactSuspended) {
		t.Fatalf("a compaction whose end ran the held suspension answered %v, want ErrCompactSuspended", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateSuspended)
	if got := h.claim().SuspendedBy; got != SuspendedByOperator {
		t.Fatalf("the claim is suspended by %q, want the operator whose hold ended the compaction", got)
	}
	h.wantPrompts(ladderSends)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}
}

func TestACompactionThatEndsInATurnUnderAHeldSuspensionSaysTheClaimWasNotGivenBack(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	owed := h.pending().ID
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.must(StreamTurnStart{Claim: h.token})
	held := RequestSuspend{Claim: h.token, By: SuspendedByOperator, Reason: "the operator is draining the daemon"}
	if err := h.handle(held); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the suspension answered %v, want it held for the turn's end", err)
	}
	release()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactSuspended) {
		t.Fatalf("a compaction that ended in a turn under a held suspension answered %v, want ErrCompactSuspended", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateWorking)
	if got := h.claim(); !got.SuspensionHeld || got.Compacting {
		t.Fatalf("the claim holds %v and reports Compacting %v, want the hold kept for the turn's end and the compaction over",
			got.SuspensionHeld, got.Compacting)
	}
	h.wantPrompts(ladderSends)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}

	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateSuspended)
	h.wantPrompts(ladderSends)
}

func TestACompactionOfAClaimASuspensionIsHeldOverIsNotTaken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	suspendedBy(h, SuspendedByDaemon)
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the operator suspended it", By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("operator suspend during launch = %v, want ErrSuspendHeld", err)
	}
	h.connect()
	h.register()
	h.rt.FailSuspend(errors.New("the runtime refused the stop"))
	if err := h.handle(RequestReady{Claim: testToken, Generation: h.generation(), Session: session}); err == nil {
		t.Fatal("ready with a failed operator suspend succeeded, want the runtime failure")
	}
	if got := h.claim(); got.State != StateReady || !got.SuspensionHeld {
		t.Fatalf("after the failed ready-time stop %+v, want ready with the operator hold intact", got)
	}
	h.rt.FailSuspend(nil)

	err := h.m.Compact(h.ctx, testCompactInstructions)

	var refused *RefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("a compaction of a claim a suspension is held over answered %v, want a *RefusedError", err)
	}
	if refused.State != StateReady {
		t.Fatalf("the refusal names state %s, want %s: the state the hold found the claim in",
			refused.State, StateReady)
	}
	if errors.Is(err, ErrCompactNotTaken) {
		t.Fatalf("the refusal answers %v, want no ErrCompactNotTaken: a held claim is refused in its state", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if asked := h.conn.Compactions(); len(asked) != 0 {
		t.Fatalf("Oh My Pi was asked %+v, want nothing: the claim was never taken", asked)
	}
	h.wantState(StateReady)
	if got := h.claim(); !got.SuspensionHeld || got.SuspensionHeldBy != SuspendedByOperator || got.Compacting {
		t.Fatalf("the refused claim holds %v by %q and reports Compacting %v, want the operator's hold and no compaction",
			got.SuspensionHeld, got.SuspensionHeldBy, got.Compacting)
	}

	h.advance(testProbe)

	h.wantState(StateSuspended)
}

func restartedMidCompaction(t *testing.T) *harness {
	t.Helper()
	notices := 0
	h := ladderStuck(t, &notices)
	h.conn.HoldCompact()
	stopped := h.m
	go func() { _ = stopped.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.restart()

	if got := h.store.load(h.token).State; got != StateWorking {
		t.Fatalf("the restarted daemon reads the claim as %s, want the working the take wrote", got)
	}
	if h.m.View().Claim.Compacting {
		t.Fatal("the restored claim reports itself being compacted, want nothing of the compaction: it was the stopped daemon's memory")
	}
	return h
}

// is. The restored claim holds no compaction (restartedMidCompaction), so nothing holds its task:
// the hello publishes the owed task into that turn (reconnectedMidTurn, sendPending), as it would
// to a ready claim, and the claim stays working. The agent takes the card at its next step, and
// the end of that turn settles the task, with nothing published a second time.
func TestARestartWhileASessionIsBeingCompactedPublishesTheOwedTaskIntoTheTurnItsAgentIsIn(t *testing.T) {
	t.Parallel()
	h := restartedMidCompaction(t)
	owed := h.pending().ID
	h.conn.SetStreaming(true)

	h.connect()

	h.wantState(StateWorking)
	wantOwedSentNext(t, h, owed)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s published and not yet taken", got, owed)
	}

	// The agent takes the card in the turn it reported, and that turn ends.
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateIdle)
	wantTaskSettled(h, owed, "the end of the turn that took the card published at the hello")
	h.wantPrompts(ladderSends + 1)
}

// wantOwedSentNext is the check that the next publish after the restart's ladder carries owed,
// the task the restored claim owes.
func wantOwedSentNext(t *testing.T, h *harness, owed string) {
	t.Helper()
	prompts := h.wantPrompts(ladderSends + 1)
	if prompts[ladderSends].DeliveryID != owed {
		t.Fatalf("the publish after the restart carried %q, want the task the claim owed, %q", prompts[ladderSends].DeliveryID, owed)
	}
}

// pending and unconfirmed under the id it was published as, so the agent's take of its card once
// the handoff is over confirms it, and a publication the agent takes no card of within the bound
// is published again (noTake).
func TestARestartWhileASessionIsBeingCompactedSendsTheOwedTaskWhenItsAgentSaysNoTurnIsRunning(t *testing.T) {
	t.Parallel()
	h := restartedMidCompaction(t)
	owed := h.pending().ID
	h.conn.SetStreaming(false)

	h.connect()

	h.wantState(StateIdle)
	wantOwedSentNext(t, h, owed)
	if got := h.pending(); got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task %s kept unconfirmed until the agent takes it", got, owed)
	}
}

// restored claim stays working with the question armed, and the hello publishes the owed task all
// the same. Then a turn starts and ends with no card of the task taken in it. The task stays
// pending and unconfirmed through the turn, and its publication stands, so the turn's end
// publishes nothing again: a turn's start is no take, and a turn that took nothing settles
// nothing.
func TestARestartWhileASessionIsBeingCompactedKeepsTheOwedTaskThroughATurnThatTakesNoCardOfIt(t *testing.T) {
	t.Parallel()
	h := restartedMidCompaction(t)
	owed := h.pending().ID
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))

	h.connect()
	h.wantState(StateWorking)
	wantOwedSentNext(t, h, owed)

	h.must(StreamTurnStart{Claim: h.token})
	if got := h.claim().Pending; got == nil || got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("after a turn's start the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}
	h.must(StreamTurnEnd{Claim: h.token})

	if got := h.claim().Pending; got == nil || got.ID != owed || !got.ConfirmedAt.IsZero() {
		t.Fatalf("after that turn's end the claim holds %+v, want the task %s still owed and unconfirmed", got, owed)
	}
	h.wantPrompts(ladderSends + 1)
}
