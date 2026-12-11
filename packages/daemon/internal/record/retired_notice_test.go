package record

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestARetiredNoticeKindIsNeverWritten(t *testing.T) {
	t.Parallel()
	for _, payload := range []OutboxPayload{
		Notice{Kind: "phase-finished"},
		ControllerNotice{Kind: "phase-finished"},
	} {
		if _, err := NewOutboxRow("LEGION-208", payload, time.Now()); err == nil || !strings.Contains(err.Error(), "phase-finished") {
			t.Errorf("NewOutboxRow(%T) error = %v, want refusal naming phase-finished", payload, err)
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodeOutboxPayload(OutboxRow{Kind: payload.OutboxKind(), Issue: "LEGION-208", Payload: encoded})
		if err != nil {
			t.Errorf("old %T row did not decode: %v", payload, err)
		} else if decoded == nil {
			t.Errorf("old %T row decoded to nil", payload)
		}
	}
	if _, err := NewOutboxRow("LEGION-208", Notice{Kind: "worker-died"}, time.Now()); err != nil {
		t.Errorf("kept notice was refused: %v", err)
	}
}
