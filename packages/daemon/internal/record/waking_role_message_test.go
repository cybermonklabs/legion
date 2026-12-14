package record

import (
	"encoding/json"
	"testing"
)

func TestWakingRoleMessageCannotAlsoCarryConflict(t *testing.T) {
	valid := json.RawMessage(`{"role":"legion-legion-legion-208-implementer","body":"act","wake":{"generation":1,"phase":"implementing"}}`)
	if _, err := DecodeOutboxPayload(OutboxRow{ID: 1, Issue: "LEGION-208", Kind: OutboxKindRoleMessage, Payload: valid}); err != nil {
		t.Fatalf("refused a waking message without conflict: %v", err)
	}
	payload := json.RawMessage(`{"role":"legion-legion-legion-208-implementer","body":"act","wake":{"generation":1,"phase":"implementing"},"conflict":{"generation":1,"phase":"implementing","repo":"acme/widgets","number":1,"head":"abc"}}`)
	_, err := DecodeOutboxPayload(OutboxRow{ID: 1, Issue: "LEGION-208", Kind: OutboxKindRoleMessage, Payload: payload})
	if err == nil {
		t.Fatal("accepted a waking role message carrying a conflict")
	}
}
