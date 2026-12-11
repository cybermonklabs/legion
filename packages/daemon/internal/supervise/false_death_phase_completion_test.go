package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A false death cannot end background work or erase a completed phase assignment: the same
// process is found running before the paced replacement reaches it.
func TestAFalseDeathKeepsTheCompletedPhaseOfTheRunningProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
	}{{"same daemon", false}, {"daemon restart", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateIdle)
			want := PhaseCompletion{Session: h.claim().Session, Generation: 1, Phase: "testing", Entry: 1, Revision: 1}
			if want.Session == "" {
				t.Fatal("the fixture has no registered session")
			}
			seedCompletedWork(h, want)
			h.reportActivity("subagent")
			queueAhead(h, 1)
			h.observe(runtime.Gone)
			h.wantWaitingWake(WakeLaunch)
			if tc.restart {
				h.restart()
			}
			h.observe(runtime.Alive)
			if got := h.claim().CompletedPhase; got != want {
				t.Fatalf("a false death changed the running process's completion to %+v, want %+v", got, want)
			}
			if got := h.store.load(h.token).CompletedPhase; got != want {
				t.Fatalf("the stored completion after a false death is %+v, want %+v", got, want)
			}
		})
	}
}

func TestAnUnknownActivityReportCannotPreserveCompletedWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		report     bool
		readFails  bool
		stale      bool
		invalidate bool
	}{
		{name: "missing", invalidate: true},
		{name: "read failed", report: true, readFails: true, invalidate: true},
		{name: "before the last turn", report: true, stale: true, invalidate: true},
		{name: "fresh report of no background work", report: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			completion := PhaseCompletion{Session: h.claim().Session, Generation: 1, Phase: "testing", Entry: 1, Revision: 1}
			seedCompletedWork(h, completion)
			if tc.report {
				h.reportActivity()
			}
			if tc.stale {
				h.clock.Advance(time.Second)
				h.m.mu.Lock()
				h.m.claim.LastTurnStart = h.clock.Now()
				h.m.mu.Unlock()
			}
			if tc.readFails {
				h.store.fail("ClaimActivity", errBoom)
			}
			h.observe(runtime.Gone)
			stored := h.store.load(h.token)
			matches := stored.CompletedPhase.Matches(completion.Session, completion.Generation, completion.Phase,
				completion.PlanTask, completion.Entry, stored.WorkRevision)
			if matches == tc.invalidate {
				t.Fatalf("after %s, completion current = %v at revision %d; want %v", tc.name, matches, stored.WorkRevision, !tc.invalidate)
			}
		})
	}
}

// A retirement can commit after its reply was lost and the process was let go. Its earlier
// completion cannot certify the background work that died when that process ended.
func TestALateRetirementDoesNotRestoreCompletionAfterBackgroundLoss(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "test the change", Phase: "testing", Generation: 1,
		Entry: 4, PhaseAssignment: true, PhaseAssignmentEntry: 4})
	h.must(StreamTurnStart{Claim: h.token})
	delivery := h.promptInTurn()
	if delivery == "" {
		t.Fatal("the phase assignment has no outstanding prompt")
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.store.fail("RetireDelivery", errBoom)
	if err := h.handle(StreamPromptResult{Claim: h.token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"}); !errors.Is(err, errBoom) {
		t.Fatalf("the retirement returned %v, want the lost reply", err)
	}
	h.m.mu.Lock()
	if h.m.owedWrite == nil || h.m.owedWrite.completion.Session == "" {
		h.m.mu.Unlock()
		t.Fatal("the successful retirement was not left owed")
	}
	committed := h.m.owedWrite.completion
	generation := h.m.claim.Generation
	h.m.mu.Unlock()
	h.reportActivity("subagent")
	h.observe(runtime.Gone)
	if h.claim().Generation == generation {
		t.Fatal("the old process was not let go")
	}
	h.store.mu.Lock()
	row := h.store.claims[h.token]
	row.CompletedPhase = committed
	h.store.claims[h.token] = row
	delete(h.store.deliveries, h.token)
	h.store.mu.Unlock()
	h.store.fail("RetireDelivery", nil)
	h.observe(runtime.Alive)
	stored := h.store.load(h.token)
	if stored.WorkRevision <= committed.Revision {
		t.Fatalf("background loss left work revision %d, want a revision after %d", stored.WorkRevision, committed.Revision)
	}
	if stored.CompletedPhase.Matches(h.claim().Session, committed.Generation, committed.Phase, committed.PlanTask, committed.Entry, stored.WorkRevision) {
		t.Fatalf("the late retirement made %+v current at work revision %d after its background work died", stored.CompletedPhase, stored.WorkRevision)
	}
	current := h.claim()
	if current.WorkRevision != stored.WorkRevision {
		t.Fatalf("the rebuilt claim has work revision %d, want stored revision %d", current.WorkRevision, stored.WorkRevision)
	}
	if current.CompletedPhase.Matches(current.Session, committed.Generation, committed.Phase, committed.PlanTask, committed.Entry, current.WorkRevision) {
		t.Fatalf("the rebuilt claim made %+v current at work revision %d after its background work died", current.CompletedPhase, current.WorkRevision)
	}
}
