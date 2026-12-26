package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestARetainedTurnEndCannotEndANewerRestoredTurn(t *testing.T) {
	for _, change := range []string{"generation", "incarnation", "session", "delivery", "turn-start"} {
		t.Run(change, func(t *testing.T) {
			h, s, r := resultRecoveryHarness(t)
			r.Outcome, r.Error = runtime.OutcomeAgentBusy, busyWords
			h.must(r)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})
			c := h.store.load(h.token)
			c.State, c.Budgets.Deaths = StateWorking, 2
			c.SessionRun.Ends, c.SessionRun.Endings, c.SessionRun.TurnFinished = 2, []string{"first", "second"}, false
			switch change {
			case "generation":
				c.Generation++
			case "incarnation":
				c.Locator.Incarnation += "-next"
			case "session":
				c.Session = "ses_next"
			case "delivery":
				c.Pending.ID += "-next"
			case "turn-start":
				c.LastTurnStart = h.clock.Now().Add(time.Second)
				h.conn.SetStreaming(true)
			}
			if _, err := h.store.PutClaimAndDelivery(h.ctx, StoredClaim(c), *c.Pending); err != nil {
				t.Fatal(err)
			}
			h.advance(0)
			h.advance(testProbe)
			c = h.store.load(h.token)
			if s.reads == 0 {
				t.Fatal("setup: the changed ownership was not reread")
			}
			if c.State != StateWorking || !c.LastTurnEnd.IsZero() || c.Budgets.Deaths != 2 || c.SessionRun.Ends != 2 || c.SessionRun.TurnFinished {
				t.Fatalf("the old retained end changed the %s replacement: %+v", change, c)
			}
		})
	}
}

func TestAWrongClaimTurnEndDoesNotCompleteRetainedAccounting(t *testing.T) {
	h, _, r := resultRecoveryHarness(t)
	r.Outcome, r.Error = runtime.OutcomeAgentBusy, busyWords
	h.must(r)
	if err := h.handleQuiet(StreamTurnEnd{Claim: "legion-infra-other-architect"}); err == nil {
		t.Fatal("the wrong claim's turn end answered success")
	}
	h.advance(0)
	h.advance(testProbe)
	if c := h.store.load(h.token); c.State != StateWorking || !c.LastTurnEnd.IsZero() || len(h.prompts()) != 3 {
		t.Fatalf("a wrongly addressed turn end completed the retained busy turn: %+v", c)
	}
}
