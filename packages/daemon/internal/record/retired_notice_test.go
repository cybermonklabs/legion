package record

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A retired kind is refused when its row is built. An old architect notice of that kind still
// decodes, so the outbox can finish it unpublished. A controller notice of that kind is no
// controller notice at all: the controller table classes no phase-finished, so its row is
// refused at decode as well (TestAControllerNoticeOfAKindNoRowClassesIsRefused).
func TestARetiredNoticeKindIsNeverWritten(t *testing.T) {
	t.Parallel()
	for _, payload := range []OutboxPayload{
		Notice{Kind: "phase-finished"},
		ControllerNotice{Kind: "phase-finished"},
	} {
		if _, err := NewOutboxRow("LEGION-208", payload, time.Now()); err == nil || !strings.Contains(err.Error(), "phase-finished") {
			t.Errorf("NewOutboxRow(%T) error = %v, want refusal naming phase-finished", payload, err)
		}
	}
	encoded, err := json.Marshal(Notice{Kind: "phase-finished"})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeOutboxPayload(OutboxRow{Kind: OutboxKindNotice, Issue: "LEGION-208", Payload: encoded})
	if err != nil {
		t.Errorf("old Notice row did not decode: %v", err)
	} else if decoded == nil {
		t.Errorf("old Notice row decoded to nil")
	}
	if _, err := NewOutboxRow("LEGION-208", Notice{Kind: "worker-died"}, time.Now()); err != nil {
		t.Errorf("kept notice was refused: %v", err)
	}
}
