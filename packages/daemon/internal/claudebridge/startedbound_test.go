package claudebridge

import (
	"strings"
	"testing"
	"time"
)

// A started frame whose step ended and that gets no final state lapses at the evidence bound: it is
// answered undecided and no longer counts as a turn Claude Code runs, so a frame queued behind it
// is decided at its own bound. Here a person's Send of a plugin that takes no receipts, which waits
// behind the undecided frame until that frame's pass bound, is handed over then, stays queued with
// no turn running, and is undecided at its own bound, written once. A bridge that counts the lapsed
// frame as a running turn stops that bound for good, and the Send waits unanswered for the rest of
// the bridge's life.
func TestAFrameQueuedBehindALapsedStartedFrameIsDecidedAtItsOwnBound(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--session-id", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,assistant,result:self:0"))
	r.stepEnds()
	inbox.noAnswer()
	clock.raise(unreadBound)
	inbox.answeredUndecidedWithin("send")
	later := r.dialInbox()
	later.writeLine(map[string]any{"id": "later", "uuid": otherUUID, "message": "dispatch-later", "content": "script queued"})
	r.logged("Envoy delivery later waits")
	// The clock's ceiling is absolute: the frame's pass bound ends a bound after its lapse.
	clock.raise(2 * unreadBound)
	r.waitFor("the later Send to be handed over past the undecided frame", func() bool { return r.writes(otherUUID) == 1 })
	// Its bound starts once the bridge reads its queued row, which no log line marks, so the ceiling
	// moves a bound at a time until that bound decides it; a stopped bound never does.
	decided := "Envoy delivery later is undecided: it stayed queued with no turn running for " + unreadBound.String()
	ceiling := 2 * unreadBound
	r.waitFor("the later Send to be undecided at its own bound", func() bool {
		ceiling += unreadBound
		clock.raise(ceiling)
		return strings.Contains(r.log.String(), decided)
	})
	if n := r.writes(otherUUID); n != 1 {
		t.Fatalf("the bridge wrote the later Send %d times, want once:\n%s", n, r.recorded())
	}
}

// A started frame whose step is still open, as while a tool runs, is no lapsed frame: past many
// evidence bounds it is not undecided, and its own result and final state then decide it.
func TestAStartedFrameInAnOpenStepWaitsPastTheEvidenceBound(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--session-id", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,line:after-started,init,assistant,gate:tool,result:self:1,completed"))
	// The marker line follows the started state, so the bridge has read that state once it logs it.
	r.logged(notJSONLogged("after-started"))
	clock.raise(5 * unreadBound)
	inbox.noAnswer()
	if strings.Contains(r.log.String(), "is undecided") {
		t.Fatalf("a started frame whose step is open was undecided at the evidence bound:\n%s", r.log)
	}
	r.release("tool")
	r.stepEnds()
	if got, answered := inbox.answerWithin(5 * time.Second); !answered || got.Code == codeUndecided {
		t.Fatalf("answer = %+v (answered %t), want the frame decided by its own result, not undecided; the bridge logged:\n%s", got, answered, r.log)
	}
}

// A lapsed started frame whose row the transcript comes to hold only after its step's end, and so
// after the read that end started, is taken by the read its lapse starts, on that row, not left
// undecided.
func TestALapsedStartedFrameWhoseRowTheTranscriptHoldsIsTakenByTheReadItsLapseStarts(t *testing.T) {
	clock := &stopClock{}
	r := newRigOn(t, clock, "-p", "--session-id", sessionID)
	inbox := r.dialInbox()
	inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,assistant,result:self:0,gate:late-row,row"))
	r.stepEnds()
	r.logged("Envoy delivery send waits for the native transcript")
	inbox.noAnswer()
	if take := r.journalHolds(JournalTake, dispatchUUID); take != nil {
		t.Fatalf("the frame was taken before its row was written: %+v", take)
	}
	r.release("late-row")
	r.waitFor("the transcript to hold the frame's row", func() bool { return ownRows(t, rigTranscript(r), dispatchUUID) == 1 })
	clock.raise(unreadBound)
	r.waitFor("the read the lapse starts to take the frame on its row", func() bool {
		take := r.journalHolds(JournalTake, dispatchUUID)
		return take != nil && take.Evidence == JournalEvidenceRow
	})
	if n := r.writes(dispatchUUID); n != 1 {
		t.Fatalf("the bridge wrote the frame %d times, want once:\n%s", n, r.recorded())
	}
}
