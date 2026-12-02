package supervise

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// mergeForwardRecord stands in for the workflow record, including the issue
// each read named. No worker is in a turn between the turns of the merge itself.
type mergeForwardRecord struct {
	mu     sync.Mutex
	owed   bool
	fail   error
	issues []string
}

func (r *mergeForwardRecord) asks() { r.set(true, nil) }
func (r *mergeForwardRecord) ends() { r.set(false, nil) }

func (r *mergeForwardRecord) set(owed bool, fail error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.owed, r.fail = owed, fail
}

func (r *mergeForwardRecord) read(_ context.Context, issue string) (claim.Role, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issues = append(r.issues, issue)
	if r.fail != nil {
		return "", false, r.fail
	}
	if !r.owed {
		return "", false, nil
	}
	return claim.RoleImplementer, true, nil
}

func (r *mergeForwardRecord) asked(issue string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, got := range r.issues {
		if got == issue {
			count++
		}
	}
	return count
}

func mergeForwardHarness(t *testing.T, c Claim, record *mergeForwardRecord, set ...func(*Deps)) *takeHarness {
	t.Helper()
	return readyForHold(t, c, append([]func(*Deps){func(d *Deps) {
		d.Identity = adoptingIdentity
		d.MergeForwardOwed = record.read
		d.IssueInTurn = func(string, claim.Token) (claim.Token, bool) { return "", false }
	}}, set...)...)
}

func testersTask(h *takeHarness) {
	h.t.Helper()
	h.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 7})
}

func heldByTheMerge(t *testing.T, record *mergeForwardRecord) (*takeHarness, TaskValue) {
	t.Helper()
	h := mergeForwardHarness(t, testerClaim(), record)
	testersTask(h)
	value := wantHeldTake(t, h, HoldInTurn)
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
	return h, value
}

func wantWrittenAgain(t *testing.T, h *takeHarness, token claim.Token, after TaskValue) {
	t.Helper()
	if got, held := h.taskValues().value(token); !held || got.Number != after.Number || got.Revision <= after.Revision {
		t.Fatalf("value = %+v, %t for %s; want number %d at a revision past %d", got, held, token, after.Number, after.Revision)
	}
}

// Row 40: no role is in a turn, but an unsettled merge still holds this adoption.
func TestTakeOfAnotherRoleIsRefusedInTurnWhileAMergeForwardIsOwed(t *testing.T) {
	record := &mergeForwardRecord{}
	record.asks()
	h, _ := heldByTheMerge(t, record)
	if got := record.asked(h.claim().Issue); got == 0 {
		t.Fatalf("merge record was not read for the claim's issue %s", h.claim().Issue)
	}
}

// Row 41: a wake while the merge is owed writes nothing. Landing writes the
// same number at a newer revision; the next take adopts once.
func TestTakeHeldByAMergeForwardIsWrittenAgainWhenItLandsAndTheNextTakeAdopts(t *testing.T) {
	record := &mergeForwardRecord{}
	record.asks()
	h, refused := heldByTheMerge(t, record)
	wakeHeldTake(h)
	if got, _ := h.taskValues().value(testerToken); got != refused {
		t.Fatalf("wake while merge was still owed changed value from %+v to %+v", refused, got)
	}
	record.ends()
	wakeHeldTake(h)
	wantWrittenAgain(t, h, testerToken, refused)
	h.wantCalls("AdoptWorkingCopy", 0)
	if got := h.mustTake(); got != "test the branch" {
		t.Fatalf("take = %q; want the tester's task", got)
	}
	wakeHeldTake(h)
	h.observe(runtime.Alive)
	h.wantPrompts(1)
	h.wantCalls("AdoptWorkingCopy", 1)
}

// Row 42: a withdrawal or clearing notifies the claims by the same event.
func TestTakeHeldByAMergeForwardIsWrittenAgainWhenItIsWithdrawnOrCleared(t *testing.T) {
	for _, end := range []string{"withdrawn", "cleared"} {
		t.Run(end, func(t *testing.T) {
			record := &mergeForwardRecord{}
			record.asks()
			h, refused := heldByTheMerge(t, record)
			record.ends()
			wakeHeldTake(h)
			wantWrittenAgain(t, h, testerToken, refused)
			if got := h.mustTake(); got != "test the branch" {
				t.Fatalf("take = %q; want the tester's task", got)
			}
			h.wantCalls("AdoptWorkingCopy", 1)
		})
	}
}

// Row 43: the restarted daemon reads the hold from the same record.
func TestTakeOfARestartedDaemonIsRefusedInTurnFromTheRestoredRecord(t *testing.T) {
	record := &mergeForwardRecord{}
	record.asks()
	h, refused := heldByTheMerge(t, record)
	h.restart()
	wantHeldTake(t, h, HoldInTurn)
	h.wantCalls("AdoptWorkingCopy", 0)
	record.ends()
	wakeHeldTake(h)
	wantWrittenAgain(t, h, testerToken, refused)
	h.mustTake()
	h.wantCalls("AdoptWorkingCopy", 1)
	h.wantPrompts(1)
}

// Row 44: a task that does not adopt never reads the merge record.
func TestTakeThatAdoptsNothingIsNotHeldByAMergeForward(t *testing.T) {
	record := &mergeForwardRecord{}
	record.asks()
	h := mergeForwardHarness(t, testerClaim(), record)
	const text = "the operator asks how the branch builds"
	h.must(RequestDeliver{Claim: testerToken, Task: text})
	if got := h.mustTake(); got != text {
		t.Fatalf("take = %q; want %q", got, text)
	}
	h.wantCalls("AdoptWorkingCopy", 0)
	if got := record.asked(h.claim().Issue); got != 0 {
		t.Fatalf("merge record read %d times; want none", got)
	}
	h.must(StreamTurnStart{Claim: testerToken})
	h.must(StreamTurnEnd{Claim: testerToken})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending = %+v after the numbered report; want nil", p)
	}
	testersTask(h)
	wantHeldTake(t, h, HoldInTurn)
	h.wantCalls("AdoptWorkingCopy", 0)
}

// Row 45: the asked role's retake waits too, after the second bound took it back.
func TestTakeOfTheAskedRolesOwnPhaseTaskAfterTheSecondWaitIsRefusedInTurnWhileItsMergeIsOwed(t *testing.T) {
	record := &mergeForwardRecord{}
	h := mergeForwardHarness(t, queuedClaim(), record, withWaits)
	queueForHold(h, phase.Implementing)
	first := h.mustTake()
	h.wantCalls("AdoptWorkingCopy", 1)
	record.asks()
	h.advance(turnStartBound)
	h.wantCharges(WaitTurnStart)
	refused := wantHeldTake(t, h, HoldInTurn)
	h.wantCalls("AdoptWorkingCopy", 1)
	record.ends()
	wakeHeldTake(h)
	wantWrittenAgain(t, h, testToken, refused)
	if got := h.mustTake(); got != first {
		t.Fatalf("retake = %q; want %q", got, first)
	}
	h.wantCalls("AdoptWorkingCopy", 2)
	h.wantPrompts(2)
}

// Row 46: after either relaunch both tasks wait, and each is taken once at the landing.
func TestTakeOfARelaunchedProcessIsHeldWhileTheMergeForwardIsOwedAndTakenOnceAtTheLanding(t *testing.T) {
	for _, tc := range []struct {
		name     string
		relaunch func(*takeHarness)
	}{
		{"a death", func(h *takeHarness) {
			h.must(StreamTurnStart{Claim: testToken})
			h.observe(runtime.Gone)
			h.relaunched()
		}},
		{"a provider error's retry", func(h *takeHarness) {
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})
			if err := h.reportTurn(0, &ProviderError{Message: "overloaded_error", Status: 529}); err != nil {
				h.t.Fatal(err)
			}
			h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})
			h.wantState(StateRetired)
			h.must(RequestAskedRetry{Claim: testToken, By: SuspendedByOperator})
			h.relaunched()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := &mergeForwardRecord{}
			record.asks()
			implementer := mergeForwardHarness(t, queuedClaim(), record)
			queueForHold(implementer, phase.Implementing)
			tester, testerValue := heldByTheMerge(t, record)
			tc.relaunch(implementer)
			implementerValue := wantHeldTake(t, implementer, HoldInTurn)
			wantHeldTake(t, tester, HoldInTurn)
			implementer.wantCalls("AdoptWorkingCopy", 0)
			tester.wantCalls("AdoptWorkingCopy", 0)
			record.ends()
			wakeHeldTake(implementer)
			wakeHeldTake(tester)
			wantWrittenAgain(t, implementer, testToken, implementerValue)
			wantWrittenAgain(t, tester, testerToken, testerValue)
			if got := implementer.mustTake(); !strings.HasSuffix(got, "the pending task") {
				t.Fatalf("retake = %q; want the phase task at the end", got)
			}
			if got := tester.mustTake(); got != "test the branch" {
				t.Fatalf("take = %q; want the tester's task", got)
			}
			implementer.wantCalls("AdoptWorkingCopy", 1)
			tester.wantCalls("AdoptWorkingCopy", 1)
			implementer.wantPrompts(1)
			tester.wantPrompts(1)
		})
	}
}

func TestTakeWhoseMergeForwardReadFailedIsUndecidedWrittenAgainAndNeverAccepted(t *testing.T) {
	record := &mergeForwardRecord{}
	record.set(false, errBoom)
	h := mergeForwardHarness(t, testerClaim(), record)
	testersTask(h)
	asked := h.seen()
	if answer, err := h.takeValue(asked); answer.Outcome != "" || !errors.Is(err, errBoom) {
		t.Fatalf("take = %+v, %v; want no outcome and the read's failure", answer, err)
	}
	h.wantCalls("AdoptWorkingCopy", 0)
	h.wantPrompts(0)
	if p := h.pending(); p.taken() || h.claim().TaskTakeState != TakeRefused {
		t.Fatalf("pending = %+v with state %q; want untaken and recorded refused", p, h.claim().TaskTakeState)
	}
	if lines := h.logs.lines(takeUndecidedLine); len(lines) != 1 {
		t.Fatalf("undecided lines = %v; want one", lines)
	}
	record.ends()
	h.observe(runtime.Alive)
	wantWrittenAgain(t, h, testerToken, asked)
	written := h.records.of(valueWrittenLine)
	wantAttr(t, written[len(written)-1], "cause", TaskValueTakeFailed)
	if answer, err := h.takeValue(h.seen()); err != nil || answer.Outcome != TakeOutcomeAccepted {
		t.Fatalf("take at new revision = %+v, %v; want accepted", answer, err)
	}
	h.wantCalls("AdoptWorkingCopy", 1)
	h.wantCharges()
}
