package claudebridge

import (
	"strings"
	"testing"
)

// A Stop whose step ended a delivery unechoed waits in settling for a read of the transcript, and
// the reads keep failing past its bound, so it answers stopped and goes on waiting. It holds the
// queued Sends it may still withdraw, those queued by its step's end, until a read decides; a Send
// that came after it answered is no part of it and goes by the ordinary rules: it waits behind the
// undecided step's delivery only until that delivery's bound, and is then handed over, while the
// reads still fail. A bridge that holds every queued Send while any Stop settles leaves that later
// Send unanswered for as long as the reads fail.
func TestASettlingStopHoldsOnlyTheSendsItMayStillWithdraw(t *testing.T) {
	for _, row := range []struct {
		name string
		// between is a Send queued after the Stop's press and before its step's end; later is one
		// that comes after the Stop answered.
		between, later bool
	}{
		{name: "a Send queued before the stop's end", between: true},
		{name: "a Send after the stop's answer", later: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			clock := &stopClock{}
			r := newRigOn(t, clock, "--resume", sessionID)
			held := r.holdTranscriptIn("held")
			w, inbox := r.idleWatch(), r.dialInbox()
			inbox.writeLine(InboxDelivery{ID: "pasted", UUID: dispatchUUID, Message: "dispatch-pasted",
				Content: toolStop + " <bash-stdout>the person pasted this output</bash-stdout>"})
			r.readSucceeds(held, "", 1)
			turn := w.turnState("watch", true)
			r.expect("agent_start", nil)
			if got := r.nextRaw()["type"]; got != "legion_set_model" {
				t.Fatalf("want the step's init before the Send, got %s", got)
			}
			c := r.requestStop("stop", turn)
			r.waitInterrupts(1)
			const sendUUID = "44444444-4444-4444-8444-444444444444"
			send := r.dialInbox()
			if row.between {
				send.writeLine(InboxDelivery{ID: "between", UUID: sendUUID, Message: "dispatch-between", Content: "say between"})
				r.logged("Envoy delivery between waits")
			}
			r.release("stop-result")
			r.expect("message_end", nil)
			r.expect("agent_end", nil)
			r.readFails(held, 1)
			c.noAnswer()
			clock.raise(rereadDelay)
			r.readFails(held, 2)
			c.noAnswer()
			clock.raise(2 * rereadDelay)
			reading := r.transcriptRead(held)
			clock.raise(stopBound)
			c.stopAnswer("stop", "stopped")
			r.failRead(held, reading, 3)
			if row.later {
				send.writeLine(InboxDelivery{ID: "later", UUID: sendUUID, Message: "dispatch-later", Content: "say later"})
				r.logged("Envoy delivery later waits")
			}
			// Past the bound the step's end started for its unechoed delivery, the reads still failing.
			clock.raise(unreadBound)
			if row.later {
				r.waitFor("the later Send to be handed over past the undecided delivery", func() bool { return r.writes(sendUUID) == 1 })
				return
			}
			r.quiet()
			if n := r.writes(sendUUID); n != 0 || strings.Contains(r.recorded(), "say between") {
				t.Fatalf("the Send queued before the stop's end went to Claude Code while the stop settles:\n%s", claudeRead(r.recorded()))
			}
		})
	}
}
