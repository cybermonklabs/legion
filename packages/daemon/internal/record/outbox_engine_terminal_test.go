package record

import (
	"encoding/json"
	"testing"
)

func TestEngineTerminalOutboxKeepsTheExactAttempt(t *testing.T) {
	t.Parallel()
	row := OutboxRow{Issue: "TEST-1", Kind: "engine_session_terminal", Payload: json.RawMessage(`{"attemptId":"00000000-0000-4000-8000-000000000019"}`)}
	payload, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode an engine terminal receipt for retry: %v", err)
	}
	wire, err := json.Marshal(payload)
	if err != nil || string(wire) != string(row.Payload) {
		t.Fatalf("terminal retry lost its exact attempt: %s, %v", wire, err)
	}
	if lane := LaneOf(row.Kind); lane != LaneRecord {
		t.Fatalf("terminal receipt retry lane = %q, want %q", lane, LaneRecord)
	}
}
