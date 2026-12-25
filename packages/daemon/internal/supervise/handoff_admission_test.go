package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAFailedPublishUnderTheHandoffStaysOwedThroughAnotherTurnAndAnIdleRelease(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failPublishes(h, notify.ErrNoHolder)
	gate, _, release, compacted := takeCompactionWithSendInFlight(t, h)
	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	owed := h.pending()
	if !owed.ConfirmedAt.IsZero() {
		t.Fatalf("after the publish failed the claim holds %+v, want the task untaken", owed)
	}
	h.wantPrompts(1)

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if p := h.claim().Pending; p == nil || p.ID != owed.ID || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after an unrelated turn the claim holds %+v, want %s owed and untaken: nothing of it was published", p, owed.ID)
	}

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if got := waitFor(t, "the publish after the handoff", gate.entered); got != owed.ID {
		t.Fatalf("published %s after the handoff, want the still-owed task %s", got, owed.ID)
	}
	gate.release <- struct{}{}
	h.settle(h.m)
	h.wantPrompts(2)
	h.must(RequestSuspend{Claim: testToken, By: SuspendedByReleased})
	h.wantState(StateSuspended)

	if p := h.claim().Pending; p == nil || p.Task != "the task" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the idle release the claim holds %+v, want the task still owed and untaken", p)
	}
	if stored := h.store.load(h.token).Pending; stored == nil || stored.Task != "the task" || !stored.ConfirmedAt.IsZero() {
		t.Fatalf("after the idle release the store holds %+v, want the task still owed and untaken", stored)
	}
}

func takeCompactionWithSendInFlight(t *testing.T, h *harness) (*publishGate, string, func(), chan error) {
	t.Helper()
	return takeCompactionWithDelivery(t, h, RequestDeliver{Claim: testToken, Task: "the task", Generation: 7})
}

func takeCompactionWithDelivery(t *testing.T, h *harness, req RequestDeliver) (*publishGate, string, func(), chan error) {
	t.Helper()
	h.reach(StateReady)
	gate := h.tasks.holdPublishes()
	if err := h.m.Handle(h.ctx, req); err != nil {
		t.Fatal(err)
	}
	sent := waitFor(t, "the send", gate.entered)
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)
	return gate, sent, release, compacted
}

func publishLandsUnderTheHandoff(t *testing.T, h *harness, gate *publishGate, sent string) {
	t.Helper()
	gate.release <- struct{}{}
	releaseEveryPublish(t, gate)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if p := h.pending(); p.ID != sent || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the publish landed under the compaction the claim holds %+v, want %s read and untaken", p, sent)
	}
}

func releaseEveryPublish(t *testing.T, gate *publishGate) {
	t.Helper()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-gate.entered:
			case <-stop:
				return
			}
			select {
			case gate.release <- struct{}{}:
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

func TestATaskPublishedUnderTheHandoffIsTakenByItsCardBeforeTheCompactionsEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	gate, sent, release, compacted := takeCompactionWithSendInFlight(t, h)
	publishLandsUnderTheHandoff(t, h, gate, sent)

	h.must(StreamTurnStart{Claim: testToken})
	h.take()

	if p := h.claim().Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("after its card was taken the claim holds %+v, want %s confirmed", p, sent)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the turn's end and the compaction's: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantPrompts(1)
}

func TestATaskPublishedUnderTheHandoffIsPublishedOnceWhenTheCompactionEndsFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	gate, sent, release, compacted := takeCompactionWithSendInFlight(t, h)
	publishLandsUnderTheHandoff(t, h, gate, sent)

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	h.wantPrompts(1)
	if got := h.state(); got != StateReady {
		t.Fatalf("the claim is %s after the compaction, want the ready it was", got)
	}
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	if p := h.claim().Pending; p == nil || p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("after its card was taken the claim holds %+v, want %s confirmed", p, sent)
	}
	h.must(StreamTurnEnd{Claim: testToken})

	if c := h.claim(); c.Pending != nil || c.ServingGeneration != 7 {
		t.Fatalf("after the turn's end: pending %+v serving %d, want the task retired and run 7 served", c.Pending, c.ServingGeneration)
	}
	h.wantPrompts(1)
}

func TestACompactionTakenWhileTheOwedTaskIsPublishedLeavesTheTaskToItsCard(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax)
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	if got := h.state(); got != StateIdle {
		t.Fatalf("after the ladder's publish the claim is %s, want it idle waiting for the take", got)
	}
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)
	if owed := h.claim().Pending; owed == nil || owed.ID != sent {
		t.Fatalf("the compaction holds the claim with %+v, want the task left under the id its publication carries, %q", owed, sent)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	if owed := h.claim().Pending; owed == nil || owed.ID != sent || owed.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after its card was taken under the compaction, want %s confirmed", owed, sent)
	}
	h.must(StreamTurnEnd{Claim: h.token})

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after the turn that took the task's card settled it", owed)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s, want it idle once the compaction and the turn are over", got)
	}
	h.wantPrompts(ladderSends + 1)
}

func TestACompactionRefusedWhileTheOwedTaskIsPublishedPublishesItNoSecondTime(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax)
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	const inATurn = "Cannot hand off while a response is in progress"
	h.conn.RefuseCompact(inATurn)

	err := h.m.Compact(h.ctx, testCompactInstructions)

	if reason := runtimeRefusalReason(err); reason != inATurn {
		t.Fatalf("compact answered %v, want Oh My Pi's own refusal", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s after the refused compaction, want it idle waiting for the take", got)
	}
	h.wantPrompts(ladderSends + 1)
	if owed := h.claim().Pending; owed == nil || owed.ID != sent {
		t.Fatalf("the claim holds %+v after the refused compaction, want the task under the id its publication carries, %q", owed, sent)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})

	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after the turn that took the task's card", owed)
	}
	h.wantPrompts(ladderSends + 1)
}

func TestTheBoundForTheTakeStartsAgainWhenTheCompactionEnds(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax)
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	before := h.claim().Budgets
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.advance(2 * testRPC)

	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantPrompts(ladderSends + 1)
	if owed := h.claim().Pending; owed == nil || owed.ID != sent || !owed.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after the compaction, want the task untaken under the id its publication carries, %q", owed, sent)
	}
	h.advance(testRPC / 2)
	h.wantPrompts(ladderSends + 1)
	if got := h.claim().Budgets; got != before {
		t.Fatalf("the claim's budgets are %+v, want %+v: a bound that ran out under the compaction charges nothing", got, before)
	}

	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	h.must(StreamTurnEnd{Claim: h.token})

	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after the turn that took the task's card", owed)
	}
	h.wantPrompts(ladderSends + 1)
}

func TestATurnThatTookTheTaskUnderTheCompactionIsChargedNothingPastItsEnd(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax)
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	before := h.claim().Budgets
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantState(StateWorking)
	h.advance(2 * testRPC)

	if got := h.claim().Budgets; got != before {
		t.Fatalf("the claim's budgets are %+v during a turn that took the task under the compaction, want %+v: nothing was charged", got, before)
	}
	if owed := h.claim().Pending; owed == nil || owed.ID != sent || owed.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want %s confirmed and worked by the turn that took it", owed, sent)
	}
	h.wantPrompts(ladderSends + 1)

	h.must(StreamTurnEnd{Claim: h.token})

	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after the end of the turn that took it", owed)
	}
	h.wantPrompts(ladderSends + 1)
}

func TestACardTakenBeforeItsPublishIsAnsweredUnderTheCompactionSettlesTheTaskOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gate := h.tasks.holdPublishes()
	const event = "event-of-the-held-publish"
	h.tasks.storeNextAs(event)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the send", gate.entered)
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)
	for _, ev := range []Event{
		StreamTurnStart{Claim: testToken},
		StreamCardTaken{Claim: testToken, EventID: event},
		StreamAnswered{Claim: testToken, Model: "anthropic/claude", StopReason: "stop", Generation: h.generation()},
		StreamTurnEnd{Claim: testToken},
	} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}

	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if owed := h.claim().Pending; owed != nil {
		t.Fatalf("the claim still owes %+v after its card, its turn's end, the publish's answer and the compaction's end", owed)
	}
	if got := h.state(); got != StateIdle {
		t.Fatalf("the claim is %s, want it idle once the compaction and the turn are over", got)
	}
	h.wantPrompts(1)
}

func TestAForeignTurnUnderTheCompactionRetiresNothingWhileTheSendIsInFlight(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	gate := h.tasks.holdPublishes()
	h.tasks.answerWith(func(taskPublish) (string, error) { return "", errBoom })
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task"}); err != nil {
		t.Fatal(err)
	}
	sent := waitFor(t, "the send", gate.entered)
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)
	for _, ev := range []Event{StreamTurnStart{Claim: testToken}, StreamTurnEnd{Claim: testToken}} {
		if err := h.m.Handle(h.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	if p := h.claim().Pending; p == nil || p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v after the foreign turn and the compaction ended, want %s kept untaken while its send is in flight", p, sent)
	}

	gate.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if p := h.pending(); p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("pending %+v after the publish failed, want %s untaken and owed", p, sent)
	}
	h.wantBudgets(Budgets{})
}
