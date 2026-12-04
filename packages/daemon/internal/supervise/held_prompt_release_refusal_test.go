package supervise

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A red test of the tester's (dispatch://INFRA-7662, R3, R4 and R5): Oh My Pi's refusal of a held
// prompt that the stream read during the get_state question that released the hold reaches the
// machine only after the release sent the task again under its id, and it must not be taken for
// the refusal of that send again.

// releasedRefusalWords is Oh My Pi's refusal of a prompt with no code, as a failed admission gives
// it, which the stream mints as runtime.OutcomePromptRefused.
const releasedRefusalWords = "No API key found for anthropic."

// refusedInNoTurnLine is the line lateRefused writes for a refusal it charges with the agent in no
// turn.
const refusedInNoTurnLine = "supervise: the agent refused an acknowledged prompt and is in no turn"

// releasedAndSentAgain holds the task's prompt at idle on the rig's connection, and has the held
// wait run out with the agent in no prompt: the hold ends, and the task goes again under its id,
// through sendConn (the rig's own connection, or a newer one registered before the wait ran out),
// where the send again waits at the gate. It fails unless all that happened.
func releasedAndSentAgain(t *testing.T, newer bool) (r *heldRig, first, sendConn *standIn) {
	t.Helper()
	r = heldAtIdle(t, queuedClaim(), heldTask())
	h := r.h
	first, sendConn = r.conn, r.conn
	if newer {
		// The shim redialled: the newer connection is registered, while its Hello still waits in
		// the machine's queue behind what the first connection read (stream.Listener.serve).
		sendConn = newStandIn()
		h.conns.Register(h.token, sendConn)
		if sendConn.Sequence() <= first.Sequence() {
			t.Fatalf("sequences %d and %d, want the newer connection's larger: this test proves nothing", first.Sequence(), sendConn.Sequence())
		}
	}
	asked := sendConn.states()
	h.clock.Advance(testRPC + time.Second) // the held wait runs out (a timer's own Handle)
	if got := sendConn.states(); got != asked+1 {
		t.Fatalf("at the end of the held wait the agent was asked get_state %d times, want once: this test proves nothing", got-asked)
	}
	if got := h.sendingNow(); got != r.sent {
		t.Fatalf("after the release the send in flight is %q, want the task again under %s: this test proves nothing", got, r.sent)
	}
	if got := sendConn.entry(t, "the send again"); got != r.sent {
		t.Fatalf("the send again went under %s, want %s", got, r.sent)
	}
	h.wantHoldEnds("at the release,", r.sent, holdEndNoPrompt)
	return r, first, sendConn
}

// The released prompt's refusal, read before the send again was written, reaches the machine
// after the send again began.
//
// The held wait's end is a timer, which calls Machine.Handle on its own goroutine, and the send's
// outcome is posted from the send's goroutine the same way; the stream's events come through the
// claim's queue (daemon's pump and feeder), behind the machine's lock. So the stream can read Oh My
// Pi's refusal of the held prompt r1, and push it as a late refusal (Conn.answer's unanswered
// slot), while the timer's decision holds the machine: its get_state answer comes on the wire right
// behind that refusal (Oh My Pi refused r1, then says it is in no prompt), the release ends the
// hold and sends the task again under its id (r2), and only then does the queued refusal of r1
// reach the machine, not replayed, under the same delivery id. The same happens on an older
// connection: the first connection pushed r1's refusal before it ended, and the newer connection,
// registered with its Hello still queued, carries the release's get_state and r2.
//
// The shim dropped its record of the delivery at r1's refusal (shimwire.Dedupe.observeResponse),
// so r2 is a new prompt Oh My Pi runs. R5: "a refusal of a request that a later prompt took the
// place of" reaches the claim "not at all"; R3 and R4: the task goes again with no charge and Oh My
// Pi gets it once. So the refusal of r1 leaves r2 alone: the task stays pending under r2's id,
// nothing is charged, r2's acknowledgement makes it the task's outstanding prompt, and no third
// prompt of the task goes while r2 is outstanding.
func TestARefusalOfTheReleasedHeldPromptIsNotTakenForTheSendAgains(t *testing.T) {
	for _, conn := range []struct {
		name  string
		newer bool
	}{
		{"on the connection of the send again", false},
		{"on an older connection than the send again's", true},
	} {
		for _, at := range []string{"while the send again is out", "after the send again's acknowledgement"} {
			t.Run(conn.name+", "+at, func(t *testing.T) {
				r, first, sendConn := releasedAndSentAgain(t, conn.newer)
				h := r.h
				acknowledged := at == "after the send again's acknowledgement"
				if acknowledged {
					sendConn.answer(nil)
					h.settle(h.m)
					if got := h.ackedEntries(); !slices.Equal(got, []string{r.sent}) {
						t.Fatalf("after the send again's acknowledgement the acknowledged prompts are %v, want %s: this test proves nothing", got, r.sent)
					}
				}

				// Oh My Pi's refusal of r1, which the stream pushed before r2 was written.
				r.handle(StreamLateRefusal{Claim: h.token, DeliveryID: r.sent, Error: releasedRefusalWords,
					Outcome: runtime.OutcomePromptRefused, ConnSequence: first.Sequence()})

				afterRefusal, budgets := h.pending(), h.budgets()
				sendConn.open()
				if acknowledged {
					r.handle(h.sweep()) // the next sweep
				} else {
					sendConn.answer(nil) // r2's acknowledgement
				}
				h.settle(h.m)

				if afterRefusal.ID != r.sent {
					t.Errorf("after the refusal of r1 the task is pending under %s, want %s still: r2 is out under that id, and Oh My Pi runs it", afterRefusal.ID, r.sent)
				}
				if budgets != (Budgets{}) {
					t.Errorf("after the refusal of r1 the budgets are %+v, want none charged: the release sent the task again with no charge", budgets)
				}
				if got := h.ackedEntries(); !slices.Equal(got, []string{r.sent}) {
					t.Errorf("at the end the acknowledged prompts are %v, want r2 (%s) outstanding as the task's prompt", got, r.sent)
				}
				want := []string{r.sent}
				if !conn.newer {
					want = []string{r.sent, r.sent}
				}
				if got := sendConn.prompted(); !slices.Equal(got, want) {
					t.Errorf("the connection was sent %v, want %v: a third prompt of the task went while r2 is outstanding, so Oh My Pi gets the task twice", got, want)
				}
				if lines := h.logs.lines(refusedInNoTurnLine); len(lines) != 0 {
					t.Errorf("the refusal of r1 was handled as the send again's (%v), want it dropped", lines)
				}
			})
		}
	}
}
