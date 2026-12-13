package supervise

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAClaimWriteStartsItsReservedContinuationBeforeCancelingGoneClaims(t *testing.T) {
	t.Parallel()
	for _, state := range append([]ClaimState{StateLaunching, StateIdle}, GoneStates()...) {
		t.Run(string(state), func(t *testing.T) {
			a := RelaunchAttempt{ID: "attempt", Phase: RelaunchEndedPhase, Continuation: RelaunchContinuation{State: ContinuationReserved, Generation: 8}}
			c := Claim{State: state, ContinuedFence: &ContinuedFence{AttemptID: "attempt", ReservationGeneration: 8, SuccessorGeneration: 8, SuccessorIncarnation: "100:200"}}
			next, err := a.AfterClaimWrite(c)
			if err != nil || next.Continuation.State != ContinuationStarted || next.Continuation.Incarnation != "100:200" {
				t.Fatalf("first write = %+v, %v", next.Continuation, err)
			}
			repeated, err := next.AfterClaimWrite(c)
			if err != nil || repeated.Continuation != next.Continuation {
				t.Fatalf("repeated fenced write = %+v, %v", repeated.Continuation, err)
			}
		})
	}
}

func TestEveryGoneStateCancelsAQueuedOrReservedContinuation(t *testing.T) {
	t.Parallel()
	for _, state := range GoneStates() {
		for _, continuation := range []ContinuationState{ContinuationQueued, ContinuationReserved} {
			a := RelaunchAttempt{ID: "attempt", Phase: RelaunchEndedPhase, Continuation: RelaunchContinuation{State: continuation, Generation: 8}}
			next, err := a.AfterClaimWrite(Claim{State: state})
			if err != nil || next.Continuation.State != ContinuationCanceled || next.OwnsContinuation() {
				t.Fatalf("%s/%s: %+v, %v", state, continuation, next, err)
			}
		}
	}
}

func TestAStaleContinuationFenceRefusesRatherThanCancelingANewerReservation(t *testing.T) {
	t.Parallel()
	a := RelaunchAttempt{ID: "attempt", Phase: RelaunchEndedPhase, Continuation: RelaunchContinuation{State: ContinuationReserved, Generation: 9}}
	_, err := a.AfterClaimWrite(Claim{State: StateRetired, ContinuedFence: &ContinuedFence{AttemptID: "attempt", ReservationGeneration: 8, SuccessorGeneration: 8, SuccessorIncarnation: "100:200"}})
	if SortClaimWriteFailure(err) != WriteRefused {
		t.Fatalf("stale fence = %v, want a refused write", err)
	}
}

func TestARetirementHoldCannotBeClearedByAPauseEnding(t *testing.T) {
	t.Parallel()
	close := RetiringRelaunch("the tree closed")
	a := RelaunchAttempt{Held: close}
	for _, ending := range []HeldEnding{{}, SuspendingRelaunch(RequestSuspend{By: SuspendedByOperator, Reason: "drain"}), SuspendingRelaunch(RequestSuspend{By: SuspendedByReleased, Pause: 7, Reason: "pause"})} {
		next := a.WithHeldEnding(ending)
		if cause, held := next.Held.Retirement(); !held || cause != "the tree closed" {
			t.Fatalf("retirement replaced by %+v", next.Held)
		}
	}
	encoded, err := json.Marshal(a.Held)
	if err != nil { t.Fatal(err) }
	var read HeldEnding
	if err := json.Unmarshal(encoded, &read); err != nil { t.Fatal(err) }
	if cause, held := read.Retirement(); !held || cause != "the tree closed" { t.Fatalf("restored hold = %+v", read) }
}

func TestAnUnclassifiedReadCannotEraseIndependentRelaunchEndEvidence(t *testing.T) {
	t.Parallel()
	loc := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "100:200", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	a := RelaunchAttempt{Target: loc, Generation: 4}
	strong := runtime.Observation{Locator: loc, Kind: runtime.Gone, OutOfMemory: true}
	next, err := a.WithEvidence(strong)
	if err != nil { t.Fatal(err) }
	next, err = next.WithEvidence(runtime.Observation{Locator: loc, Kind: runtime.Gone})
	if err != nil || next.Evidence == nil || !next.Evidence.OutOfMemory { t.Fatalf("evidence = %+v, %v", next.Evidence, err) }
	wrong := loc
	wrong.Incarnation = "101:201"
	if _, err := next.WithEvidence(runtime.Observation{Locator: wrong, Kind: runtime.Gone}); err == nil { t.Fatal("a replacement's end was accepted") }
}
