package supervise

import "testing"

// A relaunch that resumes the session keeps its Envoy holder. The operator's suspension of a ready
// claim, in no turn and with nothing running, ends no work worth telling (recordEnd), so the task
// the resumed process is sent carries the text its first copy carried. A repeat under the delivery
// id then shows the holder that same text, and it is what goes: the listener stores nothing for
// it, and the first card, which the resumed session's consumer shows again, is the take, under its
// own event id. The end of the turn that took it settles the task, and no new copy of it goes out.
// Where the session shows that card before the claim says ready, as the relay of an unanswered
// frame at the session's registration with Envoy does, the claim keeps the card for its ready,
// which takes the task from it rather than publish it again.
func TestAResumedSessionShownTheTasksUnchangedTextTakesTheFirstCardAndNoNewCopyGoes(t *testing.T) {
	t.Parallel()
	// suspendedAndResumed publishes row-1 to a ready claim, suspends the claim as the operator does
	// and resumes it, and answers the event id of the first copy. It holds that the suspension
	// left nothing to tell, which keeps the task's text as its first copy's.
	suspendedAndResumed := func(t *testing.T) (*harness, string) {
		t.Helper()
		h := newHarness(t)
		h.reach(StateReady)
		first := publishedTask(h, "row-1")
		h.must(RequestSuspend{Claim: testToken, By: SuspendedByOperator})
		h.wantState(StateSuspended)
		if ended := h.claim().EndedWork; ended.Tells() {
			t.Fatalf("the suspension of a ready claim in no turn recorded %+v to tell, want nothing: this case needs the task's text unchanged", ended)
		}
		h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
		h.wantState(StateLaunching)
		return h, first
	}
	t.Run("the first card shown after the ready", func(t *testing.T) {
		t.Parallel()
		h, first := suspendedAndResumed(t)
		h.connect()
		h.register()
		h.ready()
		sent := h.tasks.all()
		if len(sent) != 2 || sent[1].DedupeKey != "row-1" || !sent[1].Answer.Duplicate || sent[1].EventID != "" ||
			sent[1].Message != sent[0].Message || sent[1].Payload["delivery_id"] != "row-1" {
			t.Fatalf("published %+v after the resume, want row-1 again under its delivery id with its first text, a repeat that stored nothing", sent)
		}
		if p := h.pending(); p.EventID != first || p.EarlierEventID != "" || p.PublishKey != "" || !p.ConfirmedAt.IsZero() {
			t.Fatalf("pending %+v after the repeat, want row-1 untaken, under its delivery id, keeping the first copy's event id %s", p, first)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamCardTaken{Claim: testToken, EventID: first})
		h.must(StreamTurnEnd{Claim: testToken})
		wantTaskSettled(h, "row-1", "the end of the turn that took the first card")
		if got := h.tasks.all(); len(got) != 2 {
			t.Fatalf("published %+v, want no new copy of row-1", got)
		}
	})
	t.Run("the first card shown before the ready", func(t *testing.T) {
		t.Parallel()
		h, first := suspendedAndResumed(t)
		h.connect()
		h.register()
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamCardTaken{Claim: testToken, EventID: first})
		h.must(StreamTurnEnd{Claim: testToken})
		wantTaskUnsettled(h, "row-1", false, "the turn that took the first card before the ready")
		h.ready()
		wantTaskSettled(h, "row-1", "the ready of the process whose turn took the first card")
		if got := h.tasks.all(); len(got) != 1 {
			t.Fatalf("published %+v, want nothing after the resume: the ready takes row-1 from the card its session showed", got)
		}
	})
}
