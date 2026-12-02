package supervise

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The eight quarry cases also check that each refusal is stored at the current
// revision and leaves the original value available.
func TestTakeIsRefusedByEachHoldByName(t *testing.T) {
	quarry := map[string]bool{
		"issue in turn": true, "suspension": true, "update round": true, "launch waits": true,
		"stale plugin": true, "root hears": true, "provider error": true, "session not held": true,
	}
	for _, tc := range takeHoldCases() {
		if !quarry[tc.name] {
			continue
		}
		delete(quarry, tc.name)
		t.Run(tc.hold, func(t *testing.T) {
			h, _ := tc.arrange(t)
			wantHeldTake(t, h, tc.hold)
		})
	}
	if len(quarry) != 0 {
		t.Fatalf("missing quarry hold fixtures: %v", quarry)
	}
}

// A take the worker sends while its claim is not ready or idle — a turn of its own running, its
// agent not yet ready — is refused by that, in-turn or not-ready, and records the refusal at the
// revision as every hold does.
func TestTakeIsRefusedInTurnAndNotReady(t *testing.T) {
	t.Run(HoldInTurn, func(t *testing.T) {
		h := newTakeHarness(t)
		h.manualTakes()
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: h.token})
		h.must(RequestDeliver{Claim: h.token, Task: "after this turn"})
		h.wantRefused(HoldInTurn)
		if got := h.claim().TaskTakeState; got != TakeRefused {
			t.Fatalf("the claim records the take %q, want it refused at the value's revision", got)
		}
	})
	t.Run(HoldNotReady, func(t *testing.T) {
		h := newTakeHarness(t)
		h.manualTakes()
		h.reach(StateRegistered)
		h.must(RequestDeliver{Claim: h.token, Task: "the task"})
		h.wantRefused(HoldNotReady)
		if got := h.claim().TaskTakeState; got != TakeRefused {
			t.Fatalf("the claim records the take %q, want it refused at the value's revision", got)
		}
	})
}

// A take of a task the record no longer owes is answered dropped, the task retired and its value
// deleted: a task whose issue has left the phase it was queued for, and a root architect's task
// that narrows to nothing (the third drop, the ask of a round the claim left, is
// TestTakeOfAnAskOfARoundTheClaimLeftIsDroppedAndItsValueDeleted).
func TestTakeDropsATaskTheRecordNoLongerOwesAndDeletesItsValue(t *testing.T) {
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T) *takeHarness
	}{
		{name: "the issue has left the task's phase", arrange: func(t *testing.T) *takeHarness {
			holds := true
			h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) {
				d.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) { return holds, nil }
			})
			h.manualTakes()
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: h.token, Task: "test the branch", Phase: phase.Testing, Generation: 7})
			holds = false
			return h
		}},
		{name: "a root architect's task that names nothing now", arrange: func(t *testing.T) *takeHarness {
			h := newTakeHarnessOf(t, rootClaim(), func(d *Deps) {
				d.RootHears = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
				d.RootTask = func(context.Context, Claim, Delivery) (string, []byte, []byte, error) { return "", nil, nil, nil }
			})
			h.manualTakes()
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: rootToken, Task: "a person decided on the tree", Generation: 2, Row: 7})
			return h
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.arrange(t)
			if _, held := h.taskValues().value(h.token); !held {
				t.Fatal("the queue wrote no value; this test needs one to delete")
			}

			if answer := h.take(); answer.Outcome != TakeOutcomeDropped {
				t.Fatalf("take = %+v, want it dropped", answer)
			}

			if p := h.claim().Pending; p != nil {
				t.Fatalf("pending %+v after the drop, want none", p)
			}
			if d, held := h.store.delivery(h.token); held {
				t.Fatalf("the store still holds %+v, want the dropped task retired", d)
			}
			if _, held := h.taskValues().value(h.token); held {
				t.Fatal("the bucket still holds the dropped task's value")
			}
			if deleted := h.taskValues().deleted(); len(deleted) != 1 || deleted[0] != h.token {
				t.Fatalf("values deleted = %v, want the claim's one", deleted)
			}
		})
	}
}

// The drop test a take makes (dropUnowed) runs too when a newer task arrives behind an untaken
// task, whatever holds stand: a task the record no longer owes is dropped, its value deleted under
// the line a take's drop logs, and the newer task is queued in its place and its value written.
// Each claim here has no process, so no worker can take, and only the queue can drop the task.
// That is the daemon's TestAWorkflowStartStartsAStoppedWorkerAgain ("a production check's look
// after the issue's merge"): a tester stopped holding its testing task untaken, the issue merged
// and closed, and the production check's look that started the tester again was refused on every
// retry behind a task nobody was owed. A task the record still owes refuses the newer one, as
// before (ErrDeliveryPending). A claim whose record of its last let-go still tells gets no
// delivery of that record after this drop, where a take's drop gives it one (queueRelaunch): the
// newer task holds the slot, so the record reaches the worker in front of it, and the accepted
// take of the newer task, once the claim's process is up, carries the record's sentence in front
// of its text, once (Delivery.message).
//
// The negative control is the queue's drop removed: each of the dropped tasks refuses the newer
// task "a delivery is already pending", and the claim keeps the task nobody is owed. The record's
// case has one of its own: the record's sentence left out of the text in front of a task
// (Delivery.message), under which the newer task's take is answered the task alone.
func TestTakeDropTestRunsWhenANewerTaskArrives(t *testing.T) {
	const newer = "look at production after the merge"
	for _, tc := range []struct {
		name  string
		held  Delivery
		ended EndedWork
		// holds is the record's answer for the held task's phase (Deps.PhaseHolds).
		holds bool
		// dropped is the line the drop logs, and "" for a task the record still owes.
		dropped string
	}{
		{name: "a task whose phase the issue left",
			held:    Delivery{ID: "outbox:7", Task: "implement the plan", Phase: phase.Implementing, Generation: 7},
			dropped: "the issue has left the phase this task was queued for; it is dropped rather than taken"},
		{name: "a task whose phase the issue left, held while the relaunch's record still tells",
			held: Delivery{ID: "outbox:7", Task: "implement the plan", Phase: phase.Implementing, Generation: 7},
			ended: EndedWork{At: epoch, Cause: endDisplaced, Generation: 1, Turn: true, Background: true,
				Kinds: []string{"subagent"}, Reported: true},
			dropped: "the issue has left the phase this task was queued for; it is dropped rather than taken"},
		{name: "an older daemon's ask of an update round",
			held:    Delivery{ID: updateTaskID(testRound), Task: UpdateTask(claim.RoleImplementer, testRound, testReasons, epoch.Add(time.Hour))},
			holds:   true,
			dropped: "this task is an ask an older daemon queued for an update round; it is dropped and never taken"},
		{name: "the delivery of a relaunch's record that no longer tells",
			held: Delivery{ID: relaunchTaskID(), Task: "Your previous process ended."},
			ended: EndedWork{At: epoch, Cause: endDisplaced, Generation: 1, Turn: true, Reported: true,
				Told: true},
			holds:   true,
			dropped: "the daemon's own delivery of a relaunch's record has nothing to say, since that record no longer tells; it is dropped rather than taken"},
		{name: "a task the record still owes",
			held:  Delivery{ID: "outbox:7", Task: "implement the plan", Phase: phase.Implementing, Generation: 7},
			holds: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := queuedClaim()
			c.PluginContract = testTakeContract
			held := tc.held
			held.Number, held.QueuedAt = 1, epoch
			c.TaskWritten, c.Pending, c.EndedWork = 1, &held, tc.ended
			h := newBareTakeHarness(t)
			h.deps.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) { return tc.holds, nil }
			h.restore(c)
			h.manualTakes()
			if p := h.pending(); p.ID != held.ID || p.taken() {
				t.Fatalf("the claim holds %+v, want %s untaken: this test proves nothing", p, held.ID)
			}

			err := h.handle(RequestDeliver{Claim: h.token, Task: newer, ID: "outbox:9", Row: 9})

			if tc.dropped == "" {
				if !errors.Is(err, ErrDeliveryPending) || err.Error() != "deliver refused: a delivery is already pending" {
					t.Fatalf("the newer task was answered %v, want the pending-delivery refusal behind a task the record owes", err)
				}
				if p := h.pending(); p.ID != held.ID {
					t.Fatalf("the claim holds %+v, want the owed task %s kept", p, held.ID)
				}
				if deleted := h.taskValues().deleted(); len(deleted) != 0 {
					t.Fatalf("values deleted = %v, want none: the record owes the task", deleted)
				}
				return
			}
			if err != nil {
				t.Fatalf("the newer task was answered %v, want it queued in the place of a task nobody is owed", err)
			}
			if lines := h.logs.lines(tc.dropped, "task=1", "delivery="+held.ID); len(lines) != 1 {
				t.Fatalf("logged %v, want the take's drop line once for task 1", lines)
			}
			if deleted := h.taskValues().deleted(); len(deleted) != 1 || deleted[0] != h.token {
				t.Fatalf("values deleted = %v, want the dropped task's value deleted", deleted)
			}
			if lines := h.logs.lines(valueDeletedLine, "task=1", "cause="+valueDeletedDropped); len(lines) != 1 {
				t.Fatalf("logged %v, want task 1's value deleted under the drop's cause", lines)
			}
			if p := h.pending(); p.ID != "outbox:9" || p.Task != newer || p.Number != 2 || p.taken() {
				t.Fatalf("the claim holds %+v, want the newer task pending untaken as task 2", p)
			}
			if d, held := h.store.delivery(h.token); !held || d.ID != "outbox:9" {
				t.Fatalf("the store holds %+v (held %v), want the newer task in the dropped one's place", d, held)
			}
			if value, held := h.taskValues().value(h.token); !held || value.Number != 2 {
				t.Fatalf("the bucket holds %+v (held %v), want the newer task's value, task 2", value, held)
			}
			if !tc.ended.Tells() {
				return
			}
			// The newer task is the one the worker takes once the claim's process is up, behind
			// the record's sentence, and that take tells the record.
			h.reach(StateReady)
			if p := h.pending(); p.ID != "outbox:9" || p.Relaunch() {
				t.Fatalf("the ready claim holds %+v, want the newer task and no delivery of the record", p)
			}
			want := relaunchSentence(tc.ended, true) + "\n\n" + newer
			if got := h.mustTake(); got != want {
				t.Fatalf("the take of the newer task was answered %q, want the record's sentence in front of the task, once: %q", got, want)
			}
			if e := h.claim().EndedWork; !e.Told || e.ToldBy != "outbox:9" {
				t.Fatalf("after the take the record is %+v, want it told by the newer task's take", e)
			}
		})
	}
}

// A newer task that arrives behind an untaken task the record still owes asks the record once in
// that decision: the queue's drop test reads the issue's phase (dropUnowed), and the hold's end
// its refusal makes (offer) takes that answer rather than reading the phase again. The worker
// asked at the latest revision and was refused by a hold that has ended since, so that hold's end
// writes the value again under the owed task's number, as it did when it read the phase twice.
//
// The negative control is the queue's refusal ending the hold as every other caller does
// (offerPending): the decision reads the phase twice.
func TestTakeDropTestReadsTheRecordOnceWhenANewerTaskWaitsBehindAnOwedOne(t *testing.T) {
	reads, inTurn := 0, true
	h := newTakeHarness(t)
	h.deps.Identity = adoptingIdentity
	h.deps.IssueInTurn = func(string, claim.Token) (claim.Token, bool) { return testerToken, inTurn }
	h.deps.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) {
		reads++
		return true, nil
	}
	h.restart()
	h.manualTakes()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Phase: phase.Implementing, Generation: 7, ID: "outbox:7", Row: 7})
	h.wantRefused(HoldIssueInTurn)
	before, _ := h.taskValues().value(h.token)
	inTurn, reads = false, 0

	err := h.handle(RequestDeliver{Claim: h.token, Task: "look at production after the merge", ID: "outbox:9", Row: 9})

	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the newer task was answered %v, want the pending-delivery refusal behind a task the record owes", err)
	}
	if reads != 1 {
		t.Fatalf("the decision read the issue's phase %d times, want once: the queue's drop test asked it, and the hold's end has that answer", reads)
	}
	if after, held := h.taskValues().value(h.token); !held || after.Number != before.Number || after.Revision <= before.Revision {
		t.Fatalf("the bucket holds %+v (held %v) after the hold's end, want the owed task's value %+v written again", after, held, before)
	}
}

// A root architect's held task names decisions that can be owed to another tree by the time its
// root hears again: the take is answered with what it still names (Deps.RootTask), and the
// delivery is written narrowed, so a take sent again is answered the same narrowed text.
func TestTakeOfARootTaskIsNarrowedToWhatItStillNames(t *testing.T) {
	h := newTakeHarnessOf(t, rootClaim(), func(d *Deps) {
		d.RootHears = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
		d.RootTask = func(context.Context, Claim, Delivery) (string, []byte, []byte, error) {
			return "a person decided on this tree only", []byte(`{"decisions":[]}`), nil, nil
		}
	})
	h.manualTakes()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: rootToken, Task: "a person decided on two trees", Generation: 2, Row: 7,
		Kept: []byte(keptDecision)})

	if text := h.mustTake(); text != "a person decided on this tree only" {
		t.Fatalf("the take was answered %q, want the narrowed task", text)
	}
	p := h.pending()
	if p.Task != "a person decided on this tree only" || !bytes.Equal(p.Kept, []byte(`{"decisions":[]}`)) {
		t.Fatalf("pending %+v, want the delivery narrowed to what it still names", p)
	}
	if stored, _ := h.store.delivery(rootToken); stored.Task != p.Task || !bytes.Equal(stored.Kept, p.Kept) {
		t.Fatalf("stored delivery %+v, want the narrowing written", stored)
	}
	if again := h.mustTake(); again != "a person decided on this tree only" {
		t.Fatalf("the take sent again was answered %q, want the same narrowed text", again)
	}
}

// An accepted take is the write that tells the decisions the task names: the delivery is written
// with the take recorded on it (ConfirmedAt) and still naming what the row kept, in the claim's
// and the delivery's one write, before the take's turn starts — so a person's decision reaches
// the architect at its take rather than at a turn that may never start.
func TestTakeAcceptedWritesTheKeptDecisionsWithTheTake(t *testing.T) {
	h := newTakeHarness(t)
	h.manualTakes()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "a person decided: dispatch://LEGION-208/ask/ask-1",
		ID: "outbox:40", Row: 40, Phase: phase.Implementing, Generation: 7, Kept: []byte(keptDecision)})
	if stored, _ := h.store.delivery(testToken); stored.taken() {
		t.Fatalf("the stored delivery %+v is taken before any take; the queue tells nothing", stored)
	}

	h.mustTake()

	stored, ok := h.store.delivery(testToken)
	if !ok || !stored.awaitsStart() || !bytes.Equal(stored.Kept, []byte(keptDecision)) {
		t.Fatalf("the stored delivery after the take = %+v (held %t), want it taken, its turn to come, and still naming %q",
			stored, ok, keptDecision)
	}
	if got := h.store.load(testToken).TaskTaken; got != stored.Number {
		t.Fatalf("the stored claim records task %d taken, want %d: the take's write is the claim's and the delivery's", got, stored.Number)
	}
}

// The roles of an issue share one working copy, so a role whose take was accepted is in a turn
// for every other role of the issue until that take's turn ends (Claim.InTurn): another role's
// take of a phase task is refused issue-in-turn between the take and its turn's start, and through
// the turn, and is accepted once the turn has ended.
func TestTakeAcceptedHoldsTheIssueInTurnForAnotherRoleUntilItsTurnEnds(t *testing.T) {
	implementer := newTakeHarness(t)
	implementer.deps.Identity = adoptingIdentity
	implementer.restart()
	implementer.manualTakes()
	implementer.reach(StateReady)

	tester := newTakeHarnessOf(t, testerClaim())
	tester.deps.Identity = adoptingIdentity
	tester.deps.IssueInTurn = func(issue string, except claim.Token) (claim.Token, bool) {
		if view := implementer.m.View(); view.Issue == issue && view.Token != except && view.InTurn() {
			return view.Token, true
		}
		return "", false
	}
	tester.restart()
	tester.manualTakes()
	tester.reach(StateReady)
	tester.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 7})

	implementer.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
	implementer.mustTake()

	tester.wantRefused(HoldIssueInTurn)
	implementer.must(StreamTurnStart{Claim: testToken})
	tester.must(IssueTurnEnded{Claim: testerToken})
	tester.wantRefused(HoldIssueInTurn)
	tester.wantCalls("AdoptWorkingCopy", 0)

	implementer.must(StreamTurnEnd{Claim: testToken})
	tester.must(IssueTurnEnded{Claim: testerToken})

	if text := tester.mustTake(); text != "test the branch" {
		t.Fatalf("the tester's take after the implementer's turn ended = %q, want its task", text)
	}
	tester.wantCalls("AdoptWorkingCopy", 1)
}

// A take sent again while the first is still being answered — its adoption of the working copy
// still running — waits for that answer and is answered from it: one adoption, one acceptance,
// and one answer logged, which is no repeat from the record (answerAgain). The test runs in a
// bubble, so it reads the moment both takes are blocked rather than sleeping until they may be.
func TestTakeSentTwiceWhileTheFirstIsAnsweredWaitsForItsAnswer(t *testing.T) {
	parent := t // The harness reads the outer test deadline.
	synctest.Test(t, func(t *testing.T) {
		h := newTakeHarness(parent)
		t.Cleanup(h.cancel) // The harness context's done channel belongs to this bubble.
		gate := newGatedAdopt(h.rt)
		h.deps.Runtime = gate
		h.deps.Identity = adoptingIdentity
		h.restart()
		h.manualTakes()
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
		value := h.seen()
		request := RequestTake{Claim: testToken, Generation: h.generation(), Session: session,
			Number: value.Number, Revision: value.revision()}

		var wg sync.WaitGroup
		answers := make([]TakeAnswer, 2)
		errs := make([]error, 2)
		for i := range answers {
			wg.Go(func() { answers[i], errs[i] = h.m.Take(h.ctx, request) })
			// Every goroutine of the bubble is blocked now: the first take at the gate in its
			// adoption, and the second waiting for the first's answer — where a take that did not
			// wait would be at the gate with an adoption of its own.
			synctest.Wait()
		}
		if started := len(gate.entered); started != 1 {
			t.Fatalf("%d adoptions started while the first take was being answered, want the first's alone", started)
		}
		gate.release <- struct{}{}
		wg.Wait()
		h.m.Wait()

		for i := range answers {
			if errs[i] != nil || answers[i].Outcome != TakeOutcomeAccepted || answers[i].Text != "implement the plan" {
				t.Fatalf("take %d = %+v, %v, want it accepted with the task's text", i+1, answers[i], errs[i])
			}
		}
		h.wantCalls("AdoptWorkingCopy", 1)
		answered := h.records.of(answeredLine)
		if len(answered) != 1 {
			t.Fatalf("%q was logged %d times, want once: the second take is answered from the first's answer", answeredLine, len(answered))
		}
		wantAttr(t, answered[0], "repeat", "false")
	})
}

// A take of a number already accepted whose turn has not started is a take whose answer was lost:
// it is answered the same text and records nothing — no write, no second telling, no second
// adoption.
func TestTakeRepeatedIsAnsweredTheSameAndRecordsNothing(t *testing.T) {
	h := newTakeHarness(t)
	confirmed := 0
	h.deps.TaskConfirmed = func(Claim) { confirmed++ }
	h.deps.Identity = adoptingIdentity
	h.restart()
	h.manualTakes()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
	first := h.mustTake()
	puts, log := len(h.store.history()), h.store.deliveryLog()

	if again := h.mustTake(); again != first {
		t.Fatalf("the take sent again was answered %q, want %q", again, first)
	}
	if got := len(h.store.history()); got != puts {
		t.Errorf("the repeated take wrote the claim %d times, want none", got-puts)
	}
	if got := h.store.deliveryLog(); len(got) != len(log) {
		t.Errorf("the repeated take wrote the delivery: %v", got[len(log):])
	}
	if confirmed != 1 {
		t.Errorf("the workflow was told %d times, want once", confirmed)
	}
	h.wantCalls("AdoptWorkingCopy", 1)
}

// A take of a number the record does not owe the claim — a later number than any written, an
// earlier task's, or any number once nothing is pending — is refused not-owed and records
// nothing: no seen revision, no take state, no write.
func TestTaskNumberOfAnotherTaskIsRefusedAndRecordsNothing(t *testing.T) {
	h := newTakeHarness(t)
	h.manualTakes()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	value := h.seen()
	before, puts := h.claim(), len(h.store.history())

	// At a revision newer than the one seen, which a take of the owed task records as seen.
	later := TaskValue{Number: value.Number + 1, Epoch: value.Epoch, Revision: value.Revision + 1}
	if answer, err := h.takeValue(later); err != nil || answer.Outcome != TakeOutcomeRefused || answer.Hold != HoldNotOwed {
		t.Fatalf("the take of task %d = %+v, %v, want it refused not-owed", later.Number, answer, err)
	}
	after := h.claim()
	if after.TaskTakeState != before.TaskTakeState || after.TaskSeenRevision != before.TaskSeenRevision || after.TaskTaken != 0 {
		t.Fatalf("the claim moved from %+v to %+v, want nothing of the refused take recorded", before, after)
	}
	if got := len(h.store.history()); got != puts {
		t.Fatalf("the refused take wrote the claim %d times, want none", got-puts)
	}
	if p := h.pending(); p.taken() {
		t.Fatalf("pending %+v, want the owed task untaken", p)
	}

	// The task finished, a take of its number is not owed either: nothing is pending, and then
	// the next task is.
	h.mustTake()
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if answer, err := h.takeValue(value); err != nil || answer.Outcome != TakeOutcomeRefused || answer.Hold != HoldNotOwed {
		t.Fatalf("the take of the finished task = %+v, %v, want it refused not-owed", answer, err)
	}
	h.must(RequestDeliver{Claim: testToken, Task: "the next task"})
	if answer, err := h.takeValue(value); err != nil || answer.Outcome != TakeOutcomeRefused || answer.Hold != HoldNotOwed {
		t.Fatalf("the take of the earlier task with the next pending = %+v, %v, want it refused not-owed", answer, err)
	}
}

// A task a provider error took back keeps its number and its id: the ladder's wait refuses its
// take, and when the wait is over the same number is written again and taken again.
func TestTakeBackByAProviderErrorKeepsTheNumber(t *testing.T) {
	h := workingTakeClaim(t)
	first := h.wantPrompts(1)[0]

	h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})

	if p := h.pending(); p.taken() || p.Number != first.Number || p.ID != first.DeliveryID {
		t.Fatalf("pending %+v after the provider error, want task %d taken back under its id", p, first.Number)
	}
	if written := h.claim().TaskWritten; written != first.Number {
		t.Fatalf("the claim has written %d tasks, want %d: a take-back writes no new number", written, first.Number)
	}
	h.advance(promptRetryFirst)
	again := h.wantPrompts(2)[1]
	if again.Number != first.Number || again.DeliveryID != first.DeliveryID {
		t.Fatalf("the take after the wait = %+v, want task %d again", again, first.Number)
	}
}

// The note a provider error leaves is in front of the text of the next accepted take of its task,
// and only of that take's: the turn that follows ends with no error, and the next task is the
// task alone.
func TestTakeAfterAProviderErrorCarriesItsNote(t *testing.T) {
	h := workingTakeClaim(t)
	h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})
	note := h.pending().ProviderErrorNote
	if note == "" {
		t.Fatal("the provider error left no note on the task")
	}

	h.advance(promptRetryFirst)

	text := h.wantPrompts(2)[1].Message
	if !strings.HasPrefix(text, note) || !strings.HasSuffix(text, providerErrorTaskText) {
		t.Fatalf("the take after the wait was answered %q, want the note %q in front of the task", text, note)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.must(StreamTurnEnd{Claim: h.token})
	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending %+v after the turn ended with no error, want the task finished", p)
	}
	h.must(RequestDeliver{Claim: h.token, Task: "the next task"})
	if next := h.wantPrompts(3)[2].Message; next != "the next task" {
		t.Fatalf("the next task's take was answered %q, want the task alone", next)
	}
}

// A take from a claim a restart restored working, holding an owed task no take of it accepted,
// whose turn this daemon has heard nothing of, is the worker's word that its host is idle (R3):
// it is accepted, and the turn that follows is the take's own.
func TestTakeFromAClaimRestoredWorkingIsTheWorkersWordThatItIsIdle(t *testing.T) {
	restored := fixture(StateWorking)
	restored.Pending.ConfirmedAt, restored.TaskTaken = time.Time{}, 0
	restored.Pending.Number, restored.TaskWritten, restored.PluginContract = 1, 1, testTakeContract
	h := newBareTakeHarness(t)
	h.restore(restored)
	h.manualTakes()

	if text := h.mustTake(); text != "the task" {
		t.Fatalf("the take of the restored working claim = %q, want the task", text)
	}
	if p := h.pending(); !p.awaitsStart() {
		t.Fatalf("pending %+v, want the take accepted and its turn to come", p)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	if p := h.pending(); !p.startRecorded() {
		t.Fatalf("pending %+v, want the turn that followed the take's own", p)
	}
}

// A take of a relaunched process that meets its predecessor's take still in flight — in the
// adoption of the working copy it made with the machine's lock let go — is not that take sent
// again, though it names the same number at the same revision (nothing is written at a
// relaunch): it comes from another launch. It waits for the old take and is decided afresh, so
// what the new process asked is recorded and answered, rather than handed the old take's answer,
// which is the refusal of a launch the claim has left.
//
// The negative control is the in-flight take joined on number, epoch and revision alone
// (sameTake before this change): the new process is answered the old take's answer, and no
// adoption is made for it.
func TestTakeOfARelaunchedProcessIsDecidedAfreshWhileItsPredecessorsTakeAdopts(t *testing.T) {
	parent := t // The harness reads the outer test deadline.
	synctest.Test(t, func(t *testing.T) {
		h := newTakeHarness(parent)
		t.Cleanup(h.cancel)
		gate := newGatedAdopt(h.rt)
		h.deps.Runtime = gate
		h.deps.Identity = adoptingIdentity
		h.restart()
		h.manualTakes()
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
		value := h.seen()
		old := RequestTake{Claim: testToken, Generation: h.generation(), Session: session,
			Number: value.Number, Revision: value.revision()}

		var wg sync.WaitGroup
		var oldAnswer, newAnswer TakeAnswer
		var oldErr, newErr error
		wg.Go(func() { oldAnswer, oldErr = h.m.Take(h.ctx, old) })
		synctest.Wait()
		if started := len(gate.entered); started != 1 {
			t.Fatalf("%d adoptions started, want the old process's take in its adoption", started)
		}

		h.observe(runtime.Gone)
		h.relaunched()
		if now, _ := h.taskValues().value(testToken); now != value {
			t.Fatalf("the bucket holds %+v after the relaunch, want the same value %+v: nothing is written at a relaunch", now, value)
		}
		next := old
		next.Generation = h.generation()
		wg.Go(func() { newAnswer, newErr = h.m.Take(h.ctx, next) })
		synctest.Wait()
		gate.release <- struct{}{}
		synctest.Wait()
		gate.release <- struct{}{}
		wg.Wait()
		h.m.Wait()

		if oldErr == nil && oldAnswer.Outcome == TakeOutcomeAccepted {
			t.Fatalf("the old process's take was answered %+v, want it not accepted: its process is gone, and the take the claim holds is the relaunched process's", oldAnswer)
		}
		if newErr != nil || newAnswer.Outcome != TakeOutcomeAccepted || newAnswer.Text != "implement the plan" {
			t.Fatalf("the relaunched process's take = %+v, %v, want it decided afresh and accepted with the task's text", newAnswer, newErr)
		}
		if p := h.pending(); !p.awaitsStart() {
			t.Fatalf("pending %+v, want the new process's take accepted and its turn to come", p)
		}
		h.wantCalls("AdoptWorkingCopy", 2)
	})
}

// wantRunOnce holds that task number was taken once and finished once, by its report, and that
// nothing of it is left to take: one accepted take, one finish, and no value of it in the bucket.
func (h *takeHarness) wantRunOnce(number uint64) {
	h.t.Helper()
	takes := 0
	for _, took := range h.prompts() {
		if took.Number == number {
			takes++
		}
	}
	if takes != 1 {
		h.t.Fatalf("task %d was taken %d times (%+v), want once", number, takes, h.prompts())
	}
	if p := h.claim().Pending; p != nil && p.Number == number {
		h.t.Fatalf("the claim still holds %+v, want task %d finished", p, number)
	}
	h.wantFinishedOnce(finishedByReport)
	wantAttr(h.t, h.records.of(finishedLine)[0], "task", strconv.FormatUint(number, 10))
	if value, held := h.taskValues().value(h.token); held && value.Number == number {
		h.t.Fatalf("the bucket still holds %+v, want task %d's value deleted", value, number)
	}
}

// cyberRefusal is OpenAI's cyber-policy refusal as a current pi-legion names it beside a refused
// turn: the provider's failure, with whatever status a gateway relayed it under.
func cyberRefusal(status int) *ProviderError {
	return &ProviderError{Status: status, Provider: "openai", Model: "gpt-5.5", Message: "cyber_policy: synthetic refusal text"}
}

// cyberPluginTurn is a turn that was not the take's — a phase reminder, an Envoy message, a
// background job's result — that OpenAI refused for cyber policy, as a current pi-legion reports
// it: naming no task, with the provider's failure and the class the host gave the refusal.
func (h *takeHarness) cyberTakePluginTurn(status int) {
	h.t.Helper()
	h.worker.sequence++
	h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: h.worker.sequence, Refused: true,
		Message: "cyber_policy: synthetic refusal text", ProviderError: cyberRefusal(status), Code: codeCyberPolicy})
}

// cyberTakeTurn ends the turn of the take of the pending task and reports it refused for cyber
// policy, as a current pi-legion does: the end frame, and then the report naming the task's
// number with the provider's failure and the class.
func (h *takeHarness) cyberTakeTurn(status int) error {
	h.t.Helper()
	number := h.pending().Number
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.worker.sequence++
	err := h.m.Handle(h.ctx, RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: h.worker.sequence,
		Refused: true, Message: "cyber_policy: synthetic refusal text", Task: number, ProviderError: cyberRefusal(status),
		Code: codeCyberPolicy})
	h.m.Wait()
	h.workerAsks()
	return err
}

// wantCredited fails the test unless the store holds the claim's delivery taken (ConfirmedAt set),
// carrying news as both what it holds and the copy its accepted take carried (Delivery.Carried), a
// credit once the take's turn starts.
func wantCredited(t *testing.T, h *takeHarness, when string, news []byte) Delivery {
	t.Helper()
	stored, ok := h.store.delivery(h.token)
	if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.News, news) || !bytes.Equal(stored.Carried, news) {
		t.Fatalf("stored delivery %s = %+v (held %t), want it taken carrying and crediting %s", when, stored, ok, news)
	}
	return stored
}

// takesTurnEndsWithItsReportToCome hands the claim a task its worker takes and runs that take's turn
// to its end with no report of it behind the end: the claim is idle holding the task whose turn
// ran, and the end-frame bound waits for the report that would finish it (TimerFinish,
// finishAtTurnsEnd).
func (h *takeHarness) takesTurnEndsWithItsReportToCome() {
	h.t.Helper()
	h.taskTheAgentTook()
	sent := h.pending().ID
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	if p := h.pending(); p.ID != sent || !p.startRecorded() {
		h.t.Fatalf("the task after its take's turn ended is %+v, want %s still held, its turn run and its report to come", p, sent)
	}
}

// takenEntryOne brings the claim to an accepted take of its task of entry 1, run 7, a second after
// that task was queued, with the take's turn still to come, and answers when the task was queued
// and when the take was accepted. The worker takes nothing more on its own (manualTakes).
func takenEntryOne(h *takeHarness) (queued, confirmed time.Time) {
	h.t.Helper()
	h.manualTakes()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})
	queued = h.claim().Pending.QueuedAt
	h.advance(time.Second)
	h.mustTake()
	confirmed = h.claim().Pending.ConfirmedAt
	h.wantHandshake("once a take of entry 1's task was accepted,",
		EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued, ConfirmedAt: confirmed})
	return queued, confirmed
}

// refuseAdoptions has the shim refuse every adoption of the working copy the claim's takes make,
// which charges each take's prompt budget (refusedAdoption).
func refuseAdoptions(h *takeHarness) {
	h.t.Helper()
	h.m.deps.Identity = adoptingIdentity
	h.rt.FailAdoptWorkingCopy(adoptRefusal(staleLockRefusal))
}

// owedFinishAwaitingItsTurn is a claim on the current plugin, ready, whose take of a task awaits
// its turn while the finish its report decided is owed (Machine.finishOwed): the report named the
// take's number ahead of the turn's start, the store refused the finish, and the take was then
// put back to await its turn, as a put-back leaves a take (putBack). No path of the daemon is
// shown to reach that state, so the put-back is made in memory, and the next decision writes it as
// a put-back's own write would (settle). refusing is whether the store still refuses the finish
// when this returns.
func owedFinishAwaitingItsTurn(t *testing.T, refusing bool, set ...func(*Deps)) (*takeHarness, uint64) {
	t.Helper()
	return owedFinishOfAwaitingItsTurn(t, RequestDeliver{Task: "the task whose report came ahead of its turn"}, refusing, set...)
}

// owedFinishOfAwaitingItsTurn is owedFinishAwaitingItsTurn over the task deliver queues, for a row
// that reads what the delivery carries: its run and its entry.
func owedFinishOfAwaitingItsTurn(t *testing.T, deliver RequestDeliver, refusing bool, set ...func(*Deps)) (*takeHarness, uint64) {
	t.Helper()
	h := newTakeHarnessOf(t, queuedClaim(), append([]func(*Deps){currentPlugin, withWaits}, set...)...)
	h.manualTakes()
	h.reach(StateReady)
	deliver.Claim = h.token
	h.must(deliver)
	h.mustTake()
	number := h.pending().Number
	h.store.fail("RetireDelivery", errBoom)
	if err := h.reportTurn(number, nil); err == nil {
		t.Fatal("the report whose finish the store refused answered no failure")
	}
	h.m.mu.Lock()
	p := h.m.claim.Pending
	p.TurnStarted, h.m.turns.take, h.m.reportedAhead, h.m.unsaved = false, 0, aheadReport{}, true
	owed, awaits := h.m.finishOwed, p.awaitsStart()
	h.m.mu.Unlock()
	if !owed || !awaits {
		t.Fatalf("the claim holds %+v with its finish owed %t, want task %d's take awaiting its turn with its finish owed", h.pending(), owed, number)
	}
	if !refusing {
		h.store.fail("RetireDelivery", nil)
	}
	return h, number
}

// owedFinishOverATurnThatRan is a claim on the current plugin, ready, whose take of a task ran its
// turn, started and ended, and whose finish the report naming its number decided and the store
// refused (Machine.finishOwed): the state every live order reaches, which owedFinishAwaitingItsTurn
// makes by hand over a take put back. refusing is whether the store still refuses the finish when
// this returns.
func owedFinishOverATurnThatRan(t *testing.T, refusing bool) (*takeHarness, uint64) {
	t.Helper()
	h := newTakeHarnessOf(t, queuedClaim(), currentPlugin, withWaits)
	h.manualTakes()
	h.reach(StateReady)
	number := h.takeOf("the task whose report's finish the store refused")
	h.must(StreamTurnStart{Claim: h.token})
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.store.fail("RetireDelivery", errBoom)
	if err := h.reportTurn(number, nil); err == nil {
		t.Fatal("the report whose finish the store refused answered no failure")
	}
	if !refusing {
		h.store.fail("RetireDelivery", nil)
	}
	return h, number
}

// wantOwedFinishMade holds that task number was finished once, by its report, and nothing of it
// taken back: the store records it finished, and no value of it is left for a process to take.
func (h *takeHarness) wantOwedFinishMade(number uint64) {
	h.t.Helper()
	h.wantFinishedOnce(finishedByReport)
	for _, r := range h.recordsNaming(takenBackLine, number) {
		cause, _ := r.attr("cause")
		h.t.Fatalf("task %d was taken back (%s), want it finished by its owed report", number, cause)
	}
	if p := h.claim().Pending; p != nil && p.Number == number {
		h.t.Fatalf("the claim still holds %+v, want task %d finished", p, number)
	}
	if stored := h.store.load(h.token); stored.TaskFinished != number {
		h.t.Fatalf("the store records task %d finished, want %d", stored.TaskFinished, number)
	}
	if value, held := h.taskValues().value(h.token); held && value.Number == number {
		h.t.Fatalf("the bucket still holds %+v, want task %d's value deleted", value, number)
	}
}

// recordsNaming is the records of the line message that name task number: a harness that ran an
// earlier task logs its lines too.
func (h *takeHarness) recordsNaming(message string, number uint64) []loggedRecord {
	var lines []loggedRecord
	for _, r := range h.records.of(message) {
		if task, _ := r.attr("task"); task.String() == strconv.FormatUint(number, 10) {
			lines = append(lines, r)
		}
	}
	return lines
}

// workingClaim is a ready implementer in the turn of its implementing task: where a turn that
// ends in a provider error ends. set, when it is given, changes the dependencies before the
// machine is built, which is the only way a case gives the machine the notice path
// (Deps.ProviderErrorRunReached).
func workingTakeClaim(t *testing.T, set ...func(*Deps)) *takeHarness {
	t.Helper()
	return workingTakeClaimOf(t, queuedClaim(), set...)
}

// workingClaimOf is workingClaim over the claim c, for a case the claim's role decides: what an
// operator's retry restarts, and so what the claim takes when it comes back.
//
// The task is the claim's own kind. A phase worker's names the phase and the run it was queued
// for; an architect's names neither, as the workflow queues it (Delivery.Phase).
func workingTakeClaimOf(t *testing.T, c Claim, set ...func(*Deps)) *takeHarness {
	t.Helper()
	h := newBareTakeHarness(t)
	h.token = c.Token
	for _, change := range set {
		change(&h.deps)
	}
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	task := RequestDeliver{Claim: c.Token, Task: providerErrorTaskText}
	if c.Role != claim.RoleArchitect {
		task.Phase, task.Generation, task.Entry = phase.Implementing, 7, 1
	}
	h.must(task)
	h.must(StreamTurnStart{Claim: c.Token})
	return h
}

// errorTurn ends the turn the claim is working and reports it over with the provider error pe:
// the order the daemon sees, the end frame and then the worker's turn-outcome report naming the
// task, which is the whole of what the decision reads.
func (h *takeHarness) errorTurn(pe ProviderError) {
	h.t.Helper()
	number := h.pending().Number
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if err := h.reportTurn(number, &pe); err != nil {
		h.t.Fatalf("report the provider error: %v", err)
	}
}

// climbs walks the ladder's next step: nothing is taken before the wait is over, the task's value
// is written again when it is, the worker takes it, and starts its turn on it. It returns the
// text that step's take was answered with.
func (h *takeHarness) climbs(takenSoFar int, wait time.Duration) string {
	h.t.Helper()
	h.advance(wait - time.Second)
	h.wantPrompts(takenSoFar)
	h.advance(time.Second)
	takes := h.wantPrompts(takenSoFar + 1)
	h.must(StreamTurnStart{Claim: h.token})
	return takes[takenSoFar].Message
}

// cutOffStore is the store going away part way through a decision: it takes the next takes
// writes of the claim and its delivery, whatever their kind, and refuses each one after them with
// errBoom. A negative takes is a store that takes every write.
type cutOffStore struct {
	Store
	mu    sync.Mutex
	takes int
}

// providerErrorAsTheStoreGoes is a claim whose take's turn ended in a provider error of status,
// reported as the store went away: from the report on, the store takes takes writes — the
// report's own the first of them — and refuses each one after them, and it answers again once
// the report is decided. ahead is a report that comes ahead of its turn's start frame, so the
// report starts that turn itself (startedUnseen); otherwise the report follows the turn's end.
// It answers the task's number and the report's error.
func providerErrorAsTheStoreGoes(t *testing.T, status, takes int, ahead bool) (*takeHarness, uint64, error) {
	t.Helper()
	cut := &cutOffStore{takes: -1}
	through := func(d *Deps) { cut.Store, d.Store = d.Store, cut }
	var h *takeHarness
	if ahead {
		h = newTakeHarnessOf(t, queuedClaim(), currentPlugin, through)
		h.reach(StateReady)
		h.must(RequestDeliver{Claim: h.token, Task: providerErrorTaskText, Phase: phase.Implementing, Generation: 7, Entry: 1})
	} else {
		h = workingTakeClaim(t, currentPlugin, through)
		h.mustQuiet(StreamTurnEnd{Claim: h.token})
	}
	number := h.pending().Number
	cut.set(takes)
	err := h.reportTurn(number, &ProviderError{Message: "the provider answered an error", Status: status})
	cut.set(-1)
	return h, number, err
}

// refusedTakeBack is providerErrorAsTheStoreGoes with a store that takes the report's own write
// and refuses every write after it, so the report is applied and the take-back, the ladder's step
// and any failure of the claim are written nowhere. Across a restart, the daemon restarts over
// what the store holds and the worker's shim says hello: the claim's first decision.
func refusedTakeBack(t *testing.T, status int, restart, ahead bool) *takeHarness {
	t.Helper()
	h, number, err := providerErrorAsTheStoreGoes(t, status, 1, ahead)
	if !errors.Is(err, errBoom) {
		t.Fatalf("the report whose take-back the store refused = %v, want %v", err, errBoom)
	}
	stored := h.store.load(h.token)
	if p := stored.Pending; p == nil || !p.taken() || p.startRecorded() == ahead || p.ProviderErrorRetries != 0 {
		t.Fatalf("the store holds %+v, want its take standing, its turn started %v, with no ladder step", p, !ahead)
	}
	if kept := stored.TurnOutcomes; len(kept) != 1 || kept[0].Unapplied || kept[0].Task != number {
		t.Fatalf("the store keeps %+v, want the report of task %d applied", kept, number)
	}
	if restart {
		h.restart()
		h.connect()
	}
	return h
}

// wantLadderOwedLine holds that a daemon restarted over a provider error's report whose take-back
// the store refused logged that take-back's making once (ladderOwedLine), and one that did not
// restart logged none.
func (h *takeHarness) wantLadderOwedLine(restart bool) {
	h.t.Helper()
	want := map[bool]int{false: 0, true: 1}[restart]
	if lines := h.logs.lines(ladderOwedLine); len(lines) != want {
		h.t.Fatalf("logged %q, want the owed take-back's line %d times", lines, want)
	}
}

// wantTakenNoMore holds that the process next taking work, brought up by next, takes nothing of
// the task its report finished.
func (h *takeHarness) wantTakenNoMore(number uint64, next func(*takeHarness)) {
	h.t.Helper()
	sent := len(h.prompts())
	next(h)
	for _, took := range h.prompts()[sent:] {
		if took.Number == number {
			h.t.Fatalf("the next process took %+v, want nothing of task %d, which its report finished", took, number)
		}
	}
}

// wantTakesTurnStanding holds that the take of task number still stands with its turn started:
// nothing took it back, as a cut turn or otherwise.
func (h *takeHarness) wantTakesTurnStanding(number uint64, when string) {
	h.t.Helper()
	if p := h.pending(); p.Number != number || !p.startRecorded() || p.Interrupted {
		h.t.Fatalf("%s the claim holds %+v, want task %d's take standing with its turn started", when, p, number)
	}
}

// takeAcrossARestart is a claim whose process ran a task, reported as turn 1, then took the next
// one under the daemon before a restart and did what before adds, the clock moving a second
// around the take as a real one does, and that daemon restarted under the process, its shim not
// yet connected to the one that started. It answers the take's number.
func takeAcrossARestart(t *testing.T, before func(h *takeHarness), set ...func(*Deps)) (*takeHarness, uint64) {
	t.Helper()
	h := newTakeHarnessOf(t, queuedClaim(), append([]func(*Deps){currentPlugin}, set...)...)
	h.manualTakes()
	h.reach(StateReady)
	h.takeRunsItsOwnTurn("the task before the take", 1, false)
	h.clock.Advance(time.Second)
	number := h.takeOf("the take in flight across the restart")
	h.clock.Advance(time.Second)
	before(h)
	h.restart()
	return h, number
}

// givenRunRunning is the run the daemon before the restart gave the take, a run of the host's own,
// still running at the restart: the store holds the claim working, the take's turn started.
func givenRunRunning(h *takeHarness) { h.must(StreamTurnStart{Claim: h.token}) }

const (
	stoppedRun   = 5
	stoppedEntry = 3
)

// stoppedTask is the start of the phase the move stops, and returnedTask the return's own start, on
// an entry of its own.
var (
	stoppedTask = RequestDeliver{Task: "implement the plan", ID: "outbox:3",
		Phase: phase.Implementing, Generation: stoppedRun, Entry: stoppedEntry}
	returnedTask = RequestDeliver{Task: "carry the implementation on after the wait", ID: "outbox:9",
		Phase: phase.Implementing, Generation: stoppedRun, Entry: stoppedEntry + 1}
)

// stoppedPhaseHarness is a ready claim on the current plugin, so only the report naming a take's
// number finishes its task (TakesNoTask), whose issue stands in the phase its tasks are queued for
// (Deps.PhaseHolds), with every take the test's own (manualTakes).
func stoppedPhaseHarness(t *testing.T) *takeHarness {
	t.Helper()
	h := newTakeHarnessOf(t, queuedClaim(), currentPlugin, func(d *Deps) {
		d.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) { return true, nil }
	})
	h.reach(StateReady)
	h.manualTakes()
	return h
}

// restoredRootTask is the tree root architect's claim as a restart reads it: ready, its agent
// registered, holding task 1, a task of a run nobody has taken — a start row gave it, and the root
// had no architect to hear it then (Deps.RootHears). The task names no phase and a run, and the
// claim is its tree's root, so it is the one delivery supervise holds to that answer.
func restoredRootTakeTask() Claim {
	c := rootClaim()
	c.State = StateReady
	c.Generation = 3
	c.Session, c.SessionFile = session, sessionFile
	c.Locator = &runtime.Locator{
		Runtime:     runtime.RuntimeTmux,
		Claim:       rootToken,
		Incarnation: "4242:77",
		Tmux:        &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
	}
	c.DeliveredRows = []int64{7}
	c.PluginContract = testTakeContract
	c.TaskWritten = 1
	c.Pending = &Delivery{ID: "delivery-root", Number: 1, Origin: OriginPhaseStart, Task: "a person decided on the tree",
		Generation: 2, QueuedAt: epoch}
	return c
}

// promptRetryArmed is whether the ladder's wait stands for any task of the claim.
func (h *takeHarness) promptRetryArmed() bool {
	h.t.Helper()
	_, armed := h.m.timers[TimerPromptRetry]
	return armed
}

// adoptingIdentity is a role identity a take of a phase task adopts the working copy with.
func adoptingIdentity(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
	return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}, nil
}

// wantFinishedOnce holds that the claim's task was finished once, by by (finishedLine's "by").
func (h *takeHarness) wantFinishedOnce(by string) {
	h.t.Helper()
	finished := h.records.of(finishedLine)
	if len(finished) != 1 {
		h.t.Fatalf("%q was logged %d times, want once", finishedLine, len(finished))
	}
	wantAttr(h.t, finished[0], "by", by)
}

// givesARunNoTakeStartedToTheTake walks the claim to an accepted take of a task, then a run no
// take started — a background result's, which starts before the take's answer reached the worker
// — that the daemon gives to the take, and that run's end, with no report behind it yet. It
// answers the text the take was answered with.
func (h *takeHarness) givesARunNoTakeStartedToTheTake() string {
	h.t.Helper()
	h.manualTakes()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	text := h.mustTake()
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); !p.startRecorded() || p.TakenText != text {
		h.t.Fatalf("the run that started after the take is %+v, want it given to the take, its text kept", p)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	return text
}

// The task lines as an operator, the production check and the cost reading read them: whole, and
// not as the constants that carry them, for the reason startedLine and endedLine are spelled out
// (turnlog_test.go).
const (
	writtenLine       = "supervise: a task value was written"
	seenLiteral       = "supervise: a task value was reported seen"
	deletedLine       = "supervise: a task value was deleted"
	answeredLine      = "supervise: a take was answered"
	undecidedLiteral  = "supervise: a take could not be decided or recorded; it is refused at its revision, and the value is written again under its number once the task is free to take"
	takenBackLiteral  = "supervise: a task was taken back"
	finishedLine      = "supervise: a task was finished"
	promptFailed      = "supervise: prompt failure"
	retiredAfterLimit = "supervise: retired after prompt failures"
)

// decisionFailsHarness is a ready claim queued a phase task whose take's decision fails: the
// record's phase read fails (errBoom) until the case clears the answer it returns, and then
// answers that the phase holds.
func decisionFailsHarness(t *testing.T) (*takeHarness, *bool) {
	t.Helper()
	failing := true
	h := waitsHarness(t, func(d *Deps) {
		d.PhaseHolds = func(context.Context, Claim, Delivery) (bool, error) {
			if failing {
				return false, errBoom
			}
			return true, nil
		}
	})
	h.manualTakes()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
	return h, &failing
}

// takeRunsItsOwnTurn is task taken and its own turn the turn the daemon gives it, reported as
// turn sequence ahead of that turn's end frame or behind it; the report finishes the task.
func (h *takeHarness) takeRunsItsOwnTurn(task string, sequence uint64, aheadOfTheEnd bool) {
	h.t.Helper()
	number := h.takeOf(task)
	h.must(StreamTurnStart{Claim: h.token})
	if aheadOfTheEnd {
		h.reportOf(sequence, number)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	if !aheadOfTheEnd {
		h.reportOf(sequence, number)
	}
	if p := h.claim().Pending; p != nil {
		h.t.Fatalf("pending %+v after the report of task %d's turn, want it finished", p, number)
	}
}

// wantTheRunGivenATakeGivenBack holds that the claim's count of its process's turns is known and
// right: a take is given a run of the host's own, which the worker reports as turn sequence
// naming no task, and that report gives the take its turn back; the take's own turn then runs,
// is reported as the turn after it, and finishes the task. A count one turn off, too high or too
// low, numbers the run given the take another sequence than its report's, and the report gives
// nothing back, as a count not known gives nothing back.
func (h *takeHarness) wantTheRunGivenATakeGivenBack(sequence uint64) {
	h.t.Helper()
	number := h.takeOf("a take a run of the host's own meets")
	h.hostsRun()
	putBacks := len(h.logs.lines(notTheTakesTurnLine))
	h.reportOf(sequence, 0)
	if p := h.pending(); !p.awaitsStart() || len(h.logs.lines(notTheTakesTurnLine)) != putBacks+1 {
		h.t.Fatalf("after the report of the run given task %d's take, as turn %d, the claim holds %+v, want the take awaiting its turn again",
			number, sequence, p)
	}
	h.must(StreamTurnStart{Claim: h.token})
	if p := h.pending(); !p.startRecorded() {
		h.t.Fatalf("the turn after the report is %+v, want it task %d's take's", p, number)
	}
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.reportOf(sequence+1, number)
	if p := h.claim().Pending; p != nil {
		h.t.Fatalf("pending %+v after the report of task %d's own turn, want it finished", p, number)
	}
}

// wantTheCountRightFrom is a take whose own turn is the one given it, reported as turn sequence,
// every earlier turn reported before its take, and then wantTheRunGivenATakeGivenBack: a count
// not known is placed at that report, and a count known already, rightly, stays right.
func (h *takeHarness) wantTheCountRightFrom(sequence uint64) {
	h.t.Helper()
	h.takeRunsItsOwnTurn("a take whose own turn is the one given it", sequence, false)
	h.wantTheRunGivenATakeGivenBack(sequence + 1)
}

// wantStillItsTurn holds that the take of task number still has its turn started, no report
// having given it back since putBacks lines of it were logged.
func (h *takeHarness) wantStillItsTurn(number uint64, putBacks int, why string) {
	h.t.Helper()
	if p := h.pending(); p.Number != number || !p.startRecorded() || len(h.logs.lines(notTheTakesTurnLine)) != putBacks {
		h.t.Fatalf("%s the claim holds %+v, want task %d's take with its turn started", why, p, number)
	}
}

// restartedUnderALiveProcess is a claim whose process ran a task, reported as turn 1, then ran
// what before adds, and a daemon restarted under that process, its shim connected again; set
// shapes the machine's deps, as newHarnessOf's do.
func restartedUnderALiveProcess(t *testing.T, before func(h *takeHarness), set ...func(*Deps)) *takeHarness {
	t.Helper()
	h := newTakeHarnessOf(t, queuedClaim(), append([]func(*Deps){currentPlugin}, set...)...)
	h.manualTakes()
	h.reach(StateReady)
	h.takeRunsItsOwnTurn("the task before the restart", 1, false)
	before(h)
	h.restart()
	h.connect()
	return h
}

// nothingMore is no turn more before the restart.
func nothingMore(*takeHarness) {}

// turnLines is every record of line that is a turn line: the turn-outcome report writes the same
// end message with a sequence attribute of its own (turnoutcome.go), and a reader counting a
// turn's start against its end skips it, as the daemon's cost reading does (costReading.costed).
func turnLines(h *takeHarness, line string) []loggedRecord {
	var kept []loggedRecord
	for _, r := range h.records.of(line) {
		if _, reported := r.attr("sequence"); !reported {
			kept = append(kept, r)
		}
	}
	return kept
}

// repeatReport sends the turn-outcome report r again, as the worker's plugin sends a report whose
// first attempt had no answer, and fails the test on an error.
func (h *takeHarness) repeatReport(r RequestTurnOutcome) {
	h.t.Helper()
	if err := h.m.Handle(h.ctx, r); err != nil {
		h.t.Fatalf("send the report of task %d again: %v", r.Task, err)
	}
	h.m.Wait()
}

// idleClaim is an implementer that has finished its task's turn and owes nothing, which is where a
// phase worker is when its plugin's reminder fires. set changes the dependencies before the
// machine is built, as workingClaim's does, which is how a case hears the notice at
// providerErrorRunTold (Deps.ProviderErrorRunReached).
func idleTakeClaim(t *testing.T, set ...func(*Deps)) *takeHarness {
	t.Helper()
	h := newBareTakeHarness(t)
	c := queuedClaim()
	h.token = c.Token
	for _, change := range set {
		change(&h.deps)
	}
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateIdle)
	return h
}

// The two bounds at the daemon's defaults (worker_take_timeout_seconds,
// worker_turn_start_timeout_seconds).
const (
	takeBound      = 300 * time.Second
	turnStartBound = 1500 * time.Second
)

// withWaits sets R5's two bounds on deps, as the daemon sets them from its configuration.
func withWaits(d *Deps) { d.Timeouts.Take, d.Timeouts.TurnStart = takeBound, turnStartBound }

// waitsHarness is newHarness with R5's two bounds set, and whatever else set changes of the
// machine's deps before it is built.
func waitsHarness(t *testing.T, set ...func(*Deps)) *takeHarness {
	t.Helper()
	return newTakeHarnessOf(t, queuedClaim(), append([]func(*Deps){withWaits}, set...)...)
}

// wantCharges is charges, failing the test unless each charge's why begins with the wait named
// at its place.
func (h *takeHarness) wantCharges(waits ...string) {
	h.t.Helper()
	whys := h.charges()
	if len(whys) != len(waits) {
		h.t.Fatalf("charges %q, want %d naming %q", whys, len(waits), waits)
	}
	for i, wait := range waits {
		if !strings.HasPrefix(whys[i], wait+":") {
			h.t.Fatalf("charge %d's why is %q, want it to name the %s wait", i+1, whys[i], wait)
		}
	}
}

func currentPlugin(d *Deps) { d.PluginContract = d.TaskTakeContract }

func wantAttr(t *testing.T, line loggedRecord, key, want string) {
	t.Helper()
	if v, ok := line.attr(key); !ok || v.String() != want {
		t.Fatalf("line %q holds %s=%v (%v), want %q", line.message, key, v, ok, want)
	}
}

func (h *takeHarness) deliver(r RequestDeliver) {
	h.t.Helper()
	r.Claim = h.token
	h.must(r)
}

func (h *takeHarness) taskTheAgentTook() {
	h.t.Helper()
	h.must(RequestDeliver{Claim: h.token, Task: "review the pull request", ID: "outbox:42", Row: 42, Generation: 7})
	if p := h.pending(); !p.awaitsStart() {
		h.t.Fatalf("the task is %+v, want its take accepted and its turn still to come", p)
	}
}

func (s *cutOffStore) set(takes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.takes = takes
}

func (s *cutOffStore) admit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.takes < 0 {
		return nil
	}
	if s.takes == 0 {
		return errBoom
	}
	s.takes--
	return nil
}

func (s *cutOffStore) PutClaim(ctx context.Context, c Claim) error {
	if err := s.admit(); err != nil {
		return err
	}
	return s.Store.PutClaim(ctx, c)
}

func (s *cutOffStore) PutDelivery(ctx context.Context, token claim.Token, d Delivery) error {
	if err := s.admit(); err != nil {
		return err
	}
	return s.Store.PutDelivery(ctx, token, d)
}

func (s *cutOffStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error {
	if err := s.admit(); err != nil {
		return err
	}
	return s.Store.PutClaimAndDelivery(ctx, c, d)
}

func (s *cutOffStore) RetireDelivery(ctx context.Context, c Claim, id string) error {
	if err := s.admit(); err != nil {
		return err
	}
	return s.Store.RetireDelivery(ctx, c, id)
}

func (h *takeHarness) reportHeldOf(sequence, number, held uint64) {
	h.t.Helper()
	h.worker.at(h.generation())
	h.worker.sequence = max(h.worker.sequence, sequence)
	h.mustQuiet(RequestTurnOutcome{Claim: h.token, Generation: h.generation(),
		Sequence: sequence, Task: number, Held: held})
}

func (h *takeHarness) wantUnarmed(when string, kinds ...TimerKind) {
	h.t.Helper()
	for _, kind := range kinds {
		if h.armed(kind) {
			h.t.Fatalf("%s the %s timer is armed; want it unarmed", when, kind)
		}
	}
}

func (h *takeHarness) wantAwaitingItsTurn(number uint64, when string) {
	h.t.Helper()
	if p := h.pending(); p.Number != number || !p.awaitsStart() || p.Interrupted {
		h.t.Fatalf("%s the claim holds %+v, want task %d's take standing, awaiting its turn", when, p, number)
	}
}

func adoptingTakeHarness(t *testing.T) *takeHarness {
	t.Helper()
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) { d.Identity = adoptingIdentity })
	h.reach(StateReady)
	return h
}
