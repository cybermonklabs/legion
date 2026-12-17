package claudebridge

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Later frames wait behind an undecided frame F only until F's evidence bound, unreadBound from
// F's hand-over, or from an offer of F the bridge held with no sign it left Claude Code's queue:
// at that bound they go past it, however long F took to become undecided. Each row has a Send G
// wait behind F and asserts that G is handed over at that bound, not a second unreadBound after F
// became undecided, and that F, undecided and owned, is never written to Claude Code again.

// fNeverWrittenAgain writes F's line, id, again on f and fails t unless the bridge answers it
// undecided and has written F's frame to Claude Code once only, before G's.
func fNeverWrittenAgain(t *testing.T, r *rig, f *inboxClient, line any, id, fUUID, gUUID string) {
	t.Helper()
	f.writeLine(line)
	f.answeredUndecidedWithin(id)
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(fUUID) != 1 }) {
		t.Fatalf("the bridge wrote F again:\n%s", claudeRead(r.recorded()))
	}
	writtenInOrder(t, r, fUUID, gUUID)
}

// unknownVersion configures a rig's Claude Code to print no version for --version, as a release
// the bridge cannot name: with noLifecycle it is the Claude Code that reports no lifecycle state
// whose step a frame's evidence bound ends (endUndecidedStep).
func unknownVersion(t *testing.T) func(*Config) {
	return func(cfg *Config) { answerVersion(t, cfg, "garbage") }
}

// F, a person's Send Claude Code reports nothing of, is undecided at its evidence bound from its
// hand-over, and G, which waited behind F's open step, goes past F then, at that same time.
func TestASendBehindAFrameUndecidedAtItsBoundGoesPastItThen(t *testing.T) {
	held, clock := &fakeHeld{}, &advanceClock{}
	r := lifecycleShown(t, held, clock)
	handedAt := clock.time()
	c := undecidedBehindSilent(t, r, held, clock, silentScript, sendScript)
	within(t, r, "G to go past F at F's evidence bound", func() bool { return r.writes(c.gUUID) == 1 })
	if at := clock.time() - handedAt; at != unreadBound {
		t.Fatalf("G went past F %v after F's hand-over, want %v", at, unreadBound)
	}
	fNeverWrittenAgain(t, r, c.f, marked("f", dispatchUUID, silentScript), "f", dispatchUUID, c.gUUID)
}

// F, which a Claude Code of unknown version reporting no lifecycle state ended its step without
// writing or echoing, is undecided before its evidence bound, once the read after that step finds
// no row of it. G behind it goes past F at F's evidence bound from its hand-over, not unreadBound
// after that read.
func TestASendBehindAFrameAReadLeftUndecidedEarlyGoesPastItAtItsBound(t *testing.T) {
	const readAt = 10 * time.Second
	clock := &advanceClock{}
	r := startRigWith(t, noLifecycle, clock, unknownVersion(t), "-p", "--resume", sessionID)
	transcript := r.holdTranscriptIn("held")
	f := r.dialInbox()
	fLine := InboxDelivery{ID: "f", UUID: dispatchUUID, Message: "dispatch-f", Content: "dropped say never taken", TakeReceipts: true}
	f.writeLine(fLine)
	finishTranscript(t, r.transcriptRead(transcript), "")
	r.stepEnds()
	f.noAnswer()
	clock.advance(readAt)
	finishTranscript(t, r.transcriptRead(transcript), "")
	r.logged("Envoy delivery f is undecided: the read of the native transcript after its step found no row of it")
	f.undecidedAnswer("f")
	g := r.dialInbox()
	g.writeLine(InboxDelivery{ID: "g", UUID: otherUUID, Message: "dispatch-g", Content: "say G", TakeReceipts: true})
	r.logged("Envoy delivery g waits behind an input Claude Code has not decided")
	g.answeredUndecidedWithin("g")
	clock.advance(unreadBound - readAt - time.Second)
	notPastYet(t, r, otherUUID)
	clock.advance(time.Second)
	within(t, r, "G to go past F at F's evidence bound", func() bool { return r.writes(otherUUID) == 1 })
	fNeverWrittenAgain(t, r, f, fLine, "f", dispatchUUID, otherUUID)
}

// F, an agent's message whose reads failed past its bound, is offered again, and a read then finds
// no row of it: with no sign that its line left the queue of this Claude Code of unknown version,
// which reports no lifecycle state, the offer is held undecided, never written. G behind it goes
// past F unreadBound after that offer, not at once from F's first hand-over, long passed, nor
// later.
func TestASendBehindAFrameOfferedAgainWithNoSignGoesPastItAtItsBoundFromThatOffer(t *testing.T) {
	clock := &stopClock{}
	r := startRigWith(t, noLifecycle, clock, unknownVersion(t), "-p", "--session-id", sessionID)
	transcript := r.holdTranscriptIn("held")
	f := r.dialInbox()
	message := InboxDelivery{ID: "agent", UUID: dispatchUUID, Content: "dropped say an agent's message"}
	refused := func(what string) {
		t.Helper()
		if got := f.lineFor(what); got.ID != "agent" || got.OK || !strings.HasPrefix(got.Error, "cannot reconcile this delivery with the native transcript") {
			t.Fatalf("%s is %+v, want the agent's message refused as one the transcript's reads could not reconcile; the bridge logged:\n%s", what, got, r.log)
		}
	}
	f.writeLine(message)
	r.readSucceeds(transcript, "", 1)
	r.stepEnds()
	r.readFails(transcript, 1)
	clock.raise(rereadDelay)
	r.readFails(transcript, 2)
	clock.raise(rereadDelay + unreadBound)
	refused("the agent's message's answer at its bound")
	for failed := 3; failed <= 4; failed++ {
		f.writeLine(message)
		refused("the answer of the agent's message offered again")
		r.readFails(transcript, failed)
	}
	clock.raise(2*rereadDelay + unreadBound)
	r.readSucceeds(transcript, "", 2)
	loggedWithin(t, r, "Envoy delivery agent is held undecided: the bridge wrote Claude Code a line of it that did not leave Claude Code's queue unrun")
	offeredAt := clock.time()
	r.readSucceeds(transcript, "", 3)
	g := r.dialInbox()
	g.writeLine(InboxDelivery{ID: "g", UUID: otherUUID, Message: "dispatch-g", Content: "say G", TakeReceipts: true})
	r.logged("Envoy delivery g waits behind an input Claude Code has not decided")
	g.answeredUndecidedWithin("g")
	clock.raise(offeredAt + unreadBound - time.Second)
	notPastYet(t, r, otherUUID)
	clock.raise(offeredAt + unreadBound)
	within(t, r, "G to go past F at its bound from the offer", func() bool { return r.writes(otherUUID) == 1 })
	f.writeLine(message)
	f.noAnswer()
	if testwait.Holds(300*time.Millisecond, 5*time.Millisecond, func() bool { return r.writes(dispatchUUID) != 1 }) {
		t.Fatalf("the bridge wrote the agent's message again:\n%s", claudeRead(r.recorded()))
	}
	writtenInOrder(t, r, dispatchUUID, otherUUID)
}
