package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func commitOwedRetirement(t *testing.T, h *harness, completion PhaseCompletion) {
	t.Helper()
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	row := h.store.claims[h.token]
	row.CompletedPhase = completion
	h.store.claims[h.token] = row
}

func seedCompletedWork(h *harness, completion PhaseCompletion) {
	h.t.Helper()
	h.m.mu.Lock()
	h.m.claim.WorkRevision, h.m.claim.WorkRevisionOp, h.m.claim.CompletedPhase = 1, "fixture", completion
	h.m.mu.Unlock()
	h.store.mu.Lock()
	row := h.store.claims[h.token]
	row.WorkRevision, row.WorkRevisionOp, row.CompletedPhase = 1, "fixture", completion
	h.store.claims[h.token] = row
	h.store.mu.Unlock()
}

func TestFalseDeathDisproofKeepsIndependentNewWork(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateIdle)
	completion := PhaseCompletion{Session: h.claim().Session, Generation: 1, Phase: "testing", Entry: 1, Revision: 1}
	if completion.Session == "" {
		t.Fatal("the fixture has no registered session")
	}
	seedCompletedWork(h, completion)
	h.reportActivity("subagent")
	queueAhead(h, 1)
	h.observe(runtime.Gone)
	h.wantWaitingWake(WakeLaunch)
	h.observe(runtime.Alive)
	if got := h.store.load(h.token).CompletedPhase; got.Session != "" {
		t.Fatalf("false-death disproof restored %+v over a newer assignment", got)
	}
}

func TestAPausesEndCannotCertifyLostBackgroundWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		background bool
	}{{"background work dies", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h, flag := pauseHarness(t, queuedClaim())
			h.reach(StateReady)
			h.must(StreamTurnStart{Claim: h.token})
			if tc.background {
				h.reportActivity("subagent")
			} else {
				h.reportActivity()
			}
			flag.set(7)
			if err := h.handle(pauseEnd(h.token, 7)); !errors.Is(err, ErrInTurn) {
				t.Fatalf("the pause's end of a claim in a turn returned %v, want ErrInTurn", err)
			}
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(pauseEnd(h.token, 7))
			h.wantState(StateQueued)
			got := h.store.load(h.token).CompletedPhase
			if tc.background && got.Session != "" {
				t.Fatalf("the pause's end certified %+v after losing background work", got)
			}
			if !tc.background && got.Session == "" {
				t.Fatal("the pause's end discarded a completion without background loss")
			}
		})
	}
}
