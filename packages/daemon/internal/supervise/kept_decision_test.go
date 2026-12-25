package supervise

import (
	"bytes"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

const keptDecision = `{"step":"spec","approved":2,"latest":3}`

func TestAKeptDecisionOfAStartRowReachesItsClaimOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	start := RequestDeliver{Claim: testToken, Task: "A person approved version 2 of the primary document. Request approval of version 3.",
		ID: "outbox:40", Row: 40, Phase: phase.Implementing, Generation: 7, Kept: []byte(keptDecision)}

	h.must(start)

	if p := h.pending(); !bytes.Equal(p.Kept, []byte(keptDecision)) {
		t.Fatalf("the queued delivery names %q of the tree's kept decisions, want the %q the row recorded: "+
			"its confirmation is what tells them", p.Kept, keptDecision)
	}
	if rows := h.claim().DeliveredRows; !slices.Equal(rows, []int64{40}) {
		t.Fatalf("the claim records rows %v as queued, want the one row 40 it was given a task from", rows)
	}
	queued := h.store.deliveryLog()
	prompts := len(h.prompts())

	h.must(start)

	if log := h.store.deliveryLog(); !slices.Equal(log, queued) {
		t.Fatalf("the row run again wrote %v, want the %v the first run left: a second delivery of a row the claim queued "+
			"tells the decisions it names a second time", log, queued)
	}
	h.wantPrompts(prompts)

	h.must(StreamTurnStart{Claim: testToken})

	stored, ok := h.store.delivery(testToken)
	if !ok || stored.ConfirmedAt.IsZero() || !bytes.Equal(stored.Kept, []byte(keptDecision)) {
		t.Fatalf("the stored delivery after the turn started = %+v (held %t), want it confirmed and still naming %q",
			stored, ok, keptDecision)
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if d, ok := h.store.delivery(testToken); ok {
		t.Fatalf("the delivery %+v stands after the turn ended, want it retired", d)
	}
	if log := h.store.deliveryLog(); len(log) == 0 || log[len(log)-1] != "retire outbox:40" {
		t.Fatalf("the delivery writes = %v, want the retirement of outbox:40 last", log)
	}

	h.must(start)

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the row run after the telling queued %+v, want nothing: the claim was given row 40 already", p)
	}
	if _, ok := h.store.delivery(testToken); ok {
		t.Error("the row run after the telling wrote a delivery over the retired one")
	}
}
