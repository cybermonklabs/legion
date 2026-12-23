package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The rows of this file are one boundary: the publish of the claim's task, the card that takes it
// and the turn that card is read in, around a compaction, which is Oh My Pi's handoff. The handoff
// aborts no turn, and a card the session takes while it runs is taken as any card is (cardTaken).
// So whatever order the publish's answer, the card's take, its turn's end and the compaction's end
// reach the machine in, the task is published once and its own card takes it — and a send that
// ends before its publish leaves the task unsent, whatever turn runs.

// An unrelated turn under compaction cannot take a task the listener refused; idle release
// must keep the still-owed task.
func TestAFailedPublishUnderTheHandoffStaysOwedThroughAnotherTurnAndAnIdleRelease(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failPublishes(h, errBoom)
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
	// The compaction's end tries the still-owed task again. Let that attempt reach the
	// fake publisher's failure instead of leaving it blocked behind the gate.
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

// takeCompactionWithSendInFlight starts a ready claim's send of a task, holds its publish at the
// listener's door, and takes the compaction with that publish in flight, held at the connection.
// It answers the gate the publish waits at, the delivery id the send carries, the release of the
// compaction, and the channel its answer comes on.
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

// publishLandsUnderTheHandoff lets the held publish through, so the listener's answer reaches the
// machine while the handoff runs: the task is marked read and its publication stands, untaken.
// Every later publish goes at once, so a second publish the machine makes is counted rather than
// held.
func publishLandsUnderTheHandoff(t *testing.T, h *harness, gate *publishGate, sent string) {
	t.Helper()
	gate.release <- struct{}{}
	releaseEveryPublish(t, gate)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	if p := h.pending(); p.ID != sent || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the publish landed under the compaction the claim holds %+v, want %s read and untaken", p, sent)
	}
}

// releaseEveryPublish lets every publish the gate is given from now on go at once, until the test
// ends: its cleanup stops the goroutine that releases them and waits for it to return.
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

// The publish lands while the handoff runs, and the agent takes the task's card in a turn that
// starts and ends before the compaction's end. The card is the take whatever the handoff does, so
// it confirms the task: the worker calls the daemon inside that turn, and the entry those calls
// serve is the confirmed task's. That turn's end settles the task once the compaction gives the
// claim back, and the task is published once.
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

// The same publish, and the compaction's end reaches the machine before the card's take. The claim
// given back does not publish the task a second time: its publication stands, and the bound for its
// take runs from the compaction's end (compactEnded, sendPending). The card taken then confirms the
// task, and the end of its turn settles it.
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

// The same publish, the compaction ends, and the agent takes no card of it within the bound for
// its take. The agent had the task and did not take it, so the bound charges a missed turn
// (noTake), as it does with no handoff, and the task goes again under its key: a repeat the
// listener answers from the message it holds, which the session never shows twice. The task stays
// read and untaken, since its card may still be taken.
func TestATaskPublishedUnderTheHandoffWhoseCardIsNotTakenGoesAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	gate, sent, release, compacted := takeCompactionWithSendInFlight(t, h)
	publishLandsUnderTheHandoff(t, h, gate, sent)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	missed := h.claim().Budgets
	missed.PromptFailures++

	h.advance(testRPC)
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	if got := h.claim().Budgets; got != missed {
		t.Fatalf("the claim's budgets are %+v after the bound for the take ran out, want %+v: one missed take charged", got, missed)
	}
	published := h.tasks.all()
	if len(published) != 2 || published[1].DedupeKey != sent || published[1].Payload["delivery_id"] != sent {
		t.Fatalf("published %+v, want the task and then the task again under %s", published, sent)
	}
	if p := h.pending(); p.ID != sent || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after the bound the claim holds %+v, want %s still read and untaken", p, sent)
	}
}

// publishedPhaseTask has a phase task's publish land under the handoff and lets the compaction
// end, so the task's publication stands and the bound for its take is armed. It answers the
// harness and the delivery id.
func publishedPhaseTask(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t)
	gate, sent, release, compacted := takeCompactionWithDelivery(t, h,
		RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 7})
	publishLandsUnderTheHandoff(t, h, gate, sent)
	release()
	if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
		t.Fatalf("compact: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	return h, sent
}

// A missed take under a handoff charges one attempt. The retry still uses the same key and a
// subsequent unrelated turn takes nothing. Only a card takes the task.
func TestAnUnrelatedTurnAfterAPhaseTaskIsPublishedAgainTakesNothing(t *testing.T) {
	h, sent := publishedPhaseTask(t)
	missed := h.claim().Budgets
	missed.PromptFailures++

	h.advance(2 * testRPC)
	h.wantState(StateReady)
	if got := h.claim().Budgets; got != missed {
		t.Fatalf("budgets after the bound for the take ran out = %+v, want %+v: one missed take charged", got, missed)
	}

	h.must(StreamTurnStart{Claim: testToken})
	if p := h.claim().Pending; p == nil || p.ID != sent || !p.ConfirmedAt.IsZero() {
		t.Fatalf("after an unrelated turn the claim holds %+v, want %s untaken", p, sent)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	published := h.tasks.all()
	if len(published) != 2 || published[1].Payload["delivery_id"] != sent || published[1].DedupeKey != sent {
		t.Fatalf("published %+v, want the task again under %s", published, sent)
	}
	if got := h.claim().Budgets; got != missed {
		t.Fatalf("budgets after the publish again = %+v, want %+v: charged nothing more", got, missed)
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
}

// The ladder has just published the owed task, with the bound for its take armed, when the
// compaction starts. A handoff aborts no turn, so the card still takes the task during
// compaction and the terminal end settles it. Publishing it again would present it twice.
func TestACompactionTakenWhileTheOwedTaskIsPublishedLeavesTheTaskToItsCard(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax) // the ladder's next step publishes the owed task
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
	// The worker calls the daemon inside this turn, so the card's take confirms the task: the
	// entry those calls serve is the confirmed task's (Claim.ServingEntry).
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

// The same publication, and Oh My Pi refuses the handoff at once, as the pinned build refuses one
// asked for while a turn runs. The compaction's end gives the claim back with the card still to
// take, and publishes nothing: the publication stands (compactEnded, sendPending). The card's take
// and the end of its turn settle the task.
func TestACompactionRefusedWhileTheOwedTaskIsPublishedPublishesItNoSecondTime(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax) // the ladder's next step publishes the owed task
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

// The bound for the take of the published task runs out while Oh My Pi writes the handoff, and a
// working claim ignores it. The handoff's end arms it again, from the moment the agent can take the
// card: Oh My Pi takes no card into a turn while it writes the handoff document, so the take has
// not been late and nothing is charged, and the claim given back does not publish the task a
// second time (compactEnded, sendPending).
func TestTheBoundForTheTakeStartsAgainWhenTheCompactionEnds(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax) // the ladder's next step publishes the owed task
	sent := h.wantPrompts(ladderSends + 1)[ladderSends].DeliveryID
	before := h.claim().Budgets
	release := h.conn.HoldCompact()
	compacted := make(chan error, 1)
	go func() { compacted <- h.m.Compact(h.ctx, testCompactInstructions) }()
	waitForCompacting(t, h)

	h.advance(2 * testRPC) // the bound armed at the publish runs out under the compaction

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

// The agent takes the published task's card in a turn that starts while Oh My Pi still writes the
// handoff and runs past the compaction's end. The take disarmed the bound, so the compaction's end
// gives the claim back working for that turn, arms no bound for a take that has come, and nothing
// is charged however long the turn runs; the end of the turn settles the task.
func TestATurnThatTookTheTaskUnderTheCompactionIsChargedNothingPastItsEnd(t *testing.T) {
	t.Parallel()
	notices := 0
	h := ladderStuck(t, &notices)
	h.advance(promptRetryMax) // the ladder's next step publishes the owed task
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
	h.advance(2 * testRPC) // past the bound a take that never came would be charged at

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

// The agent takes the task's card and its turn ends, all while the compaction keeps the claim
// working, before the publish's own answer reaches the machine: the card names the event id that
// publish stored, which the machine learns only from that answer. The card is kept for the answer
// to match (Machine.cards), with the end of the turn that read it, so the answer takes the task and
// settles it as the turn's end would have had the answer come first (taskPublished). The
// compaction's end then retires the task: no task stays owed, the claim is idle, and nothing is
// published again.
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

// The send of a task is still on its way when the compaction is taken, and an Envoy turn starts and
// ends while Oh My Pi writes the handoff. A turn's start takes no task (turnStarted), so neither
// the turn's end nor the compaction's end retires it. The publish then fails, which takes nothing
// back and charges nothing: the task is owed again rather than retired unsent.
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
