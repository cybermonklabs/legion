package record

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A retired kind is refused when its row is built. An old architect notice of that kind still
// decodes, so the outbox can finish it unpublished. A controller notice of that kind is refused
// before, by the controller table (TestAControllerNoticeOfAKindNoRowClassesIsRefused).
func TestARetiredNoticeKindIsNeverWritten(t *testing.T) {
	t.Parallel()
	if _, err := NewOutboxRow("LEGION-208", Notice{Kind: "phase-finished"}, time.Now()); err == nil || !strings.Contains(err.Error(), `"phase-finished" is retired`) {
		t.Errorf("NewOutboxRow(Notice{phase-finished}) error = %v, want the refusal of a retired kind", err)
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
