package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// owedCompletedAssignment leaves a successful phase task's retirement owed after its write fails.
func owedCompletedAssignment(t *testing.T) (*harness, PhaseCompletion) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "test the change", Phase: "testing", Generation: 1,
		Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
	h.must(StreamTurnStart{Claim: h.token})
	delivery := h.promptInTurn()
	if delivery == "" {
		t.Fatal("the assignment has no outstanding prompt")
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(StreamPromptResult{Claim: h.token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"}); !errors.Is(err, errBoom) {
		t.Fatalf("the retirement returned %v, want the lost answer", err)
	}
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	if h.m.owedWrite == nil || h.m.owedWrite.retire == "" || h.m.owedWrite.completion.Session == "" {
		t.Fatal("the completed assignment has no owed retirement")
	}
	return h, h.m.owedWrite.completion
}

// commitOwedRetirement represents the earlier transaction committing after its answer was lost.
func commitOwedRetirement(t *testing.T, h *harness, completion PhaseCompletion) {
	t.Helper()
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	row := h.store.claims[h.token]
	row.CompletedPhase = completion
	h.store.claims[h.token] = row
	delete(h.store.deliveries, h.token)
}

// seedCompletedWork installs a valid stored certificate before the event ordering under test.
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

func TestOwedSuccessCannotOutliveBackgroundLoss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		background bool
	}{{"background work dies", true}, {"no background work", false}} {
		t.Run(tc.name, func(t *testing.T) {
			h, completion := owedCompletedAssignment(t)
			if tc.background {
				h.reportActivity("subagent")
			} else {
				h.reportActivity()
			}
			h.observe(runtime.Gone)
			h.store.fail("RetireDelivery", nil)
			h.observe(runtime.Alive)
			got := h.store.load(h.token).CompletedPhase
			if tc.background && got.Session != "" {
				t.Fatalf("repair restored %+v after background work died", got)
			}
			if !tc.background && got != completion {
				t.Fatalf("repair changed completed work without background loss: got %+v, want %+v", got, completion)
			}
		})
	}
}

func TestRepairKeepsALaterUnwrittenBackgroundInvalidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		invalidate bool
	}{{"later background loss", true}, {"no later loss", false}} {
		t.Run(tc.name, func(t *testing.T) {
			h, completion := owedCompletedAssignment(t)
			commitOwedRetirement(t, h, completion)
			if tc.invalidate {
				h.reportActivity("subagent")
				h.store.fail("PutClaim", errBoom)
				err := h.handle(RequestEnd{Claim: h.token})
				if err != nil && !errors.Is(err, errBoom) {
					t.Fatalf("the background-loss event returned %v", err)
				}
				if !h.claim().EndedWork.Background {
					t.Fatal("the fixture did not record the background loss")
				}
				h.store.fail("PutClaim", nil)
			}
			h.store.fail("RetireDelivery", nil)
			h.must(Timer{Claim: h.token, Kind: TimerPromptRetry})
			got := h.store.load(h.token).CompletedPhase
			if tc.invalidate && got.Session != "" {
				t.Fatalf("repair restored %+v over later background loss", got)
			}
			if !tc.invalidate && got != completion {
				t.Fatalf("repair lost a valid completion: got %+v, want %+v", got, completion)
			}
		})
	}
}

func TestAnOrdinaryUpdateCannotEraseACommittedRetirement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		repairFails bool
	}{{"repair still fails", true}, {"repair lands first", false}} {
		t.Run(tc.name, func(t *testing.T) {
			h, completion := owedCompletedAssignment(t)
			commitOwedRetirement(t, h, completion)
			if !tc.repairFails {
				h.store.fail("RetireDelivery", nil)
			}
			h.openUpdate(testRound, testReasons)
			if got := h.store.load(h.token).CompletedPhase; got != completion {
				t.Fatalf("the non-invalidating update changed %+v to %+v", completion, got)
			}
		})
	}
}

func TestAnOwedRetirementKeepsTheNewRegisteredSession(t *testing.T) {
	t.Parallel()
	h, completed := owedCompletedAssignment(t)
	h.m.mu.Lock()
	h.m.claim.Session = "fresh-session"
	h.m.mu.Unlock()
	h.store.fail("RetireDelivery", nil)
	h.must(Timer{Claim: h.token, Kind: TimerPromptRetry})
	got := h.store.load(h.token)
	if got.Session != "fresh-session" || got.Pending != nil || got.CompletedPhase.Session != "" {
		t.Fatalf("the retirement left session %q, pending %+v and completion %+v from %q; want the fresh session and no stale completion",
			got.Session, got.Pending, got.CompletedPhase, completed.Session)
	}
}

func TestFalseDeathDisproofKeepsIndependentNewWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		newAssignment bool
	}{{"no independent invalidation", false}, {"new phase assignment", true}} {
		t.Run(tc.name, func(t *testing.T) {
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
			if tc.newAssignment {
				h.must(RequestDeliver{Claim: h.token, Task: "test the new entry", Phase: "testing", Generation: 1,
					Entry: 2, PhaseAssignment: true, PhaseAssignmentEntry: 2})
			}
			h.observe(runtime.Alive)
			got := h.store.load(h.token).CompletedPhase
			if tc.newAssignment && got.Session != "" {
				t.Fatalf("false-death disproof restored %+v over a newer assignment", got)
			}
			if !tc.newAssignment && got != completion {
				t.Fatalf("false-death disproof lost %+v, got %+v", completion, got)
			}
		})
	}
}

// A pause's end cannot certify a completion whose background work its end kills: the end meets
// the claim in its turn and changes nothing (ErrInTurn), the turn ends with a background writer
// still running, and the end asked again then lets the process go with that work.
func TestAPausesEndCannotCertifyLostBackgroundWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		background bool
	}{{"background work dies", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h, flag := pauseHarness(t, queuedClaim())
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "test the change", Phase: "testing", Generation: 1,
				Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
			h.must(StreamTurnStart{Claim: h.token})
			delivery := h.promptInTurn()
			if delivery == "" {
				t.Fatal("the assignment has no outstanding prompt")
			}
			if tc.background {
				h.reportActivity("subagent")
			} else {
				h.reportActivity()
			}
			flag.set(7)
			if err := h.handle(pauseEnd(h.token, 7)); !errors.Is(err, ErrInTurn) {
				t.Fatalf("the pause's end of a claim in a turn returned %v, want ErrInTurn", err)
			}
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			h.must(StreamPromptResult{Claim: h.token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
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
