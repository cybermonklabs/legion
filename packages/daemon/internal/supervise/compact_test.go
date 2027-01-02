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

func TestACompactionStartsTheRunOfProviderErrorsAgainSoItIsHandedOnASecondTime(t *testing.T) {
	t.Parallel()
	notices := 0

	if notices != 2 {
		t.Fatalf("the runs were handed on %d times, want 2: once for each of the two runs that reached", notices)
	}
}

func runtimeRefusalReason(err error) string {
	var refusal interface{ RefusalReason() string }
	if errors.As(err, &refusal) {
		return refusal.RefusalReason()
	}
	return ""
}

func TestAClaimBeingCompactedIsBusyUntilTheCompactionEnds(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()

	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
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
	compacted := make(chan error, 1)
	go func() {}()

	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
}

func TestATurnThatStartsDuringACompactionKeepsTheClaimWorkingUntilItEnds(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()

	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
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

func TestACompactionWhoseEndTheStoreWouldNotWriteSaysTheClaimWasNotGivenBack(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()

	err := testwait.Receive(t, "the compaction's answer", compacted)
	if !errors.Is(err, ErrCompactNotEnded) {
		t.Fatalf("a compaction whose end the store would not write answered %v, want ErrCompactNotEnded", err)
	}
}

func TestACompactionWhoseClaimLosesItsProcessLeavesTheOwedTaskToTheRelaunch(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose claim lost its process answered %v, want ErrCompactProcessGone", err)
	}

}

func TestACompactionWhoseRelaunchWaitsItsTurnLeavesTheOwedTaskToThatTurn(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose claim's relaunch waits its turn answered %v, want ErrCompactProcessGone", err)
	}

}

func TestAParkedRelaunchRefusedAtItsTurnRecordsThatItsProcessIsGone(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()
	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose claim's relaunch waits its turn answered %v, want ErrCompactProcessGone", err)
	}

}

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

				if !end.after {
				}
				if end.after {
				}

			})
		}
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

func TestARunningVerdictGivesTheClaimBackFromACompactionAFalseDeathDroppedThroughEveryRow(t *testing.T) {
	t.Parallel()
	verdicts := []struct {
		name string
		find func(t *testing.T, h *harness, waiting WakeWaiting, kept runtime.Locator) error
	}{
		{"the runtime's report while the relaunch waits", func(t *testing.T, h *harness, _ WakeWaiting, kept runtime.Locator) error {
			return h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: kept, Kind: runtime.Alive, At: h.clock.Now()}})
		}},
		{"a closed connection's probe"},
		{"an uncertain probe's retry", func(t *testing.T, h *harness, waiting WakeWaiting, kept runtime.Locator) error {
			refuseParkedRelaunch(t, h, waiting, kept)
			h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain}, fake.ProbeResult{Kind: runtime.Alive})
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

				h.observe(runtime.Gone)
				_ = h.wantWaitingWake(WakeLaunch)
				release()
				if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
					t.Fatalf("premise: the compaction that ended while its process was taken for dead answered %v, want ErrCompactProcessGone", err)
				}
				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

				testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

				if view := h.m.View(); view.State != back || view.Compacting || view.Locator == nil {
					t.Errorf("the claim is %s over %+v reporting Compacting %v, want it given back %s over, as the compaction found it",
						view.State, view.Locator, view.Compacting, back)
				}
			})
		}
	}
}

func TestACompactionWhoseDisplacedRelaunchWaitsItsTurnLeavesTheOwedTaskToThatTurn(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose displaced claim's relaunch waits its turn answered %v, want ErrCompactProcessGone", err)
	}

}

func TestACompactionUnderAParkedRepointGivesTheClaimBackAndLeavesTheTaskToThatTurn(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()

	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("a compaction under a parked repoint answered %v, want the claim given back", err)
	}

}

func TestACompactionWhoseClaimItsDeathExhaustedGivesItBackNothing(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()

	if err := testwait.Receive(t, "the compaction's answer", compacted); !errors.Is(err, ErrCompactProcessGone) {
		t.Fatalf("a compaction whose claim its death exhausted answered %v, want ErrCompactProcessGone", err)
	}
}

func TestTheDaemonsEndOfAClaimInACompactionCutsNothingOff(t *testing.T) {
	t.Parallel()
	compacted := make(chan error, 1)
	go func() {}()

	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("the compaction answered %v, want nil: the end changed nothing of the claim it gives back", err)
	}

}

func TestARestartWhileASessionIsBeingCompactedSendsNothingWhileItsAgentIsInATurn(t *testing.T) {
	t.Parallel()
	h := restartedMidCompaction(t)
	h.conn.SetStreaming(true)

	h.connect()

	h.wantState(StateWorking)

	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateIdle)
}

func wantOwedSentNext(t *testing.T, h *harness, owed string) {
	t.Helper()
}

func TestARestartWhileASessionIsBeingCompactedSendsTheOwedTaskAtTheTurnEndItsShimReplays(t *testing.T) {
	t.Parallel()
	h := restartedMidCompaction(t)
	h.conn.SetStreaming(false)

	h.connect()
	h.wantState(StateWorking)
	h.must(StreamTurnEnd{Claim: h.token})

	h.wantState(StateIdle)
}

func TestARestartWhileASessionIsBeingCompactedKeepsTheOwedTaskThroughATurnThatNamesNoDelivery(t *testing.T) {
	t.Parallel()
	h := restartedMidCompaction(t)
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))

	h.connect()
	h.wantState(StateWorking)

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})

}

func TestARestartWhileASessionIsBeingCompactedConfirmsTheOwedTaskAtAStartThatNamesIt(t *testing.T) {
	t.Parallel()
	h := restartedMidCompaction(t)
	h.conn.FailGetState(errors.New("the shim did not answer get_state in time"))

	h.connect()
	h.wantState(StateWorking)

	h.must(StreamTurnStart{Claim: h.token})
}
