package supervise

import (
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A red test of the tester's (dispatch://INFRA-7662, R3, R4 and R5): Oh My Pi's refusal of a held
// prompt the daemon released with the agent in no prompt reaches the machine after that release,
// before or after the next sweep sends the task again under its id, and it must not be taken for
// the refusal of that send again. The refusal names the released prompt's request id
// (StreamLateRefusal's RequestID), which the send's end gave the machine (runtime's
// PromptRequestError).

// releasedRefusalWords is Oh My Pi's refusal of a prompt with no code, as a failed admission gives
// it, which the stream mints as runtime.OutcomePromptRefused.
const releasedRefusalWords = "No API key found for anthropic."

// refusedInNoTurnLine is the line lateRefused writes for a refusal it charges with the agent in no
// turn.
const refusedInNoTurnLine = "supervise: the agent refused an acknowledged prompt and is in no turn"

// released holds the task's prompt (r1) at idle on the rig's connection, and has the held wait run
// out with the agent in no prompt, asked through sendConn (the rig's own connection, or a newer one
// registered before the wait ran out): the hold ends. The release sends nothing in its own decision
// (R4); a release that sends at once is an error of this row, which goes on so that it also fails
// where the refusal is taken for that send. It fails unless the hold ended.
func released(t *testing.T, newer bool) (r *heldRig, first, sendConn *standIn) {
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
	h.wantHoldEnds("at the release,", r.sent, holdEndNoPrompt)
	if got := h.sendingNow(); got != "" {
		t.Errorf("the release sent %s in its own decision, want nothing: the task goes again at the next sweep", got)
	}
	return r, first, sendConn
}

// sweptAgain has the next sweep send the task again under its id (r2) through sendConn, where the
// send again waits at the gate. It fails unless that happened.
func (r *heldRig) sweptAgain(t *testing.T, sendConn *standIn) {
	t.Helper()
	h := r.h
	r.handle(h.sweep())
	if got := h.sendingNow(); got != r.sent {
		t.Fatalf("after the next sweep the send in flight is %q, want the task again under %s", got, r.sent)
	}
	if got := sendConn.entry(t, "the send again"); got != r.sent {
		t.Fatalf("the send again went under %s, want %s", got, r.sent)
	}
}

// refusalOfR1 is Oh My Pi's refusal of the released prompt r1, not replayed, as the first
// connection's stream pushed it: it names r1's delivery and r1's request id.
func (r *heldRig) refusalOfR1(first *standIn) StreamLateRefusal {
	return StreamLateRefusal{Claim: r.h.token, DeliveryID: r.sent, RequestID: r.request, Error: releasedRefusalWords,
		Outcome: runtime.OutcomePromptRefused, ConnSequence: first.Sequence()}
}

// The released prompt's refusal, read by the stream before the send again was written, reaches
// the machine after the release: before the next sweep sends the task again, while that send again
// is out, or after its acknowledgement.
//
// The held wait's end is a timer, which calls Machine.Handle on its own goroutine, and the send's
// outcome is posted from the send's goroutine the same way; the stream's events come through the
// claim's queue (daemon's pump and feeder), behind the machine's lock. So the stream can read Oh My
// Pi's refusal of the held prompt r1, and push it as a late refusal (Conn.answer's unanswered
// slot), while the timer's decision holds the machine: its get_state answer comes on the wire right
// behind that refusal (Oh My Pi refused r1, then says it is in no prompt), the release ends the
// hold, and the queued refusal of r1 reaches the machine after it, not replayed, under the same
// delivery id. The same happens on an older connection: the first connection pushed r1's refusal
// before it ended, and the newer connection, registered with its Hello still queued, carries the
// release's get_state and the next sweep's send again, r2.
//
// The shim dropped its record of the delivery at r1's refusal (shimwire.Dedupe.observeResponse),
// so r2 is a new prompt Oh My Pi runs. R5: a late refusal counts only against the prompt whose
// request it names, and a refusal of a released prompt is no refusal of any later send: it charges
// nothing, moves no delivery id and sends nothing, and is logged (releasedRefusalLine) and dropped.
// R3 and R4: the task goes again with no charge and Oh My Pi gets it once. So the refusal of r1
// leaves the task alone: it stays pending under its id, nothing is charged, the next sweep sends
// r2 under that id, r2's acknowledgement makes it the task's outstanding prompt, and no third
// prompt of the task goes while r2 is outstanding.
func TestARefusalOfTheReleasedHeldPromptIsNotTakenForTheSendAgains(t *testing.T) {
	for _, conn := range []struct {
		name  string
		newer bool
	}{
		{"on the connection of the send again", false},
		{"on an older connection than the send again's", true},
	} {
		t.Run(conn.name+", before the next sweep sends the task again", func(t *testing.T) {
			r, first, sendConn := released(t, conn.newer)
			h := r.h
			sending := h.sendingNow()

			// Oh My Pi's refusal of r1, which reaches the machine before the next sweep.
			r.handle(r.refusalOfR1(first))

			if p := h.pending(); p.ID != r.sent {
				t.Errorf("after the refusal of r1 the task is pending under %s, want %s still: the refusal names the released prompt and moves no delivery id", p.ID, r.sent)
			}
			if budgets := h.budgets(); budgets != (Budgets{}) {
				t.Errorf("after the refusal of r1 the budgets are %+v, want none charged: the refusal names the released prompt", budgets)
			}
			if got := h.sendingNow(); got != sending {
				t.Errorf("after the refusal of r1 the send in flight is %q, want %q as it was: the refusal sends nothing", got, sending)
			}
			if lines := h.records.of(releasedRefusalLine); len(lines) != 1 || lines[0].level != slog.LevelInfo {
				t.Errorf("the log holds %d lines %q, want one at Info: the refusal of r1 is logged and dropped", len(lines), releasedRefusalLine)
			}
			if lines := h.logs.lines(refusedInNoTurnLine); len(lines) != 0 {
				t.Errorf("the refusal of r1 was charged as a refusal in no turn (%v), want it dropped", lines)
			}

			r.sweptAgain(t, sendConn)
			if p := h.pending(); p.ID != r.sent {
				t.Errorf("after the next sweep the task is pending under %s, want %s", p.ID, r.sent)
			}
			sendConn.open()
			sendConn.answer(nil) // r2's acknowledgement
			h.settle(h.m)
			if got := h.ackedEntries(); !slices.Equal(got, []string{r.sent}) {
				t.Errorf("at the end the acknowledged prompts are %v, want r2 (%s) outstanding as the task's prompt", got, r.sent)
			}
			h.wantBudgets(Budgets{})
		})
		for _, at := range []string{"while the send again is out", "after the send again's acknowledgement"} {
			t.Run(conn.name+", "+at, func(t *testing.T) {
				r, first, sendConn := released(t, conn.newer)
				h := r.h
				r.sweptAgain(t, sendConn)
				acknowledged := at == "after the send again's acknowledgement"
				if acknowledged {
					sendConn.answer(nil)
					h.settle(h.m)
					if got := h.ackedEntries(); !slices.Equal(got, []string{r.sent}) {
						t.Fatalf("after the send again's acknowledgement the acknowledged prompts are %v, want %s: this test proves nothing", got, r.sent)
					}
				}

				// Oh My Pi's refusal of r1, which the stream pushed before r2 was written.
				r.handle(r.refusalOfR1(first))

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
