package intake

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestAListenerWakeRetainsTheStoredMessageVerdict(t *testing.T) {
	t.Parallel()
	const role = "legion-legion-legion-208-tester"
	payload := fmt.Sprintf(`{"kind":"role_message","role":%q,"kept":true,"at":%d}`, role, time.Now().UnixMilli())
	fact, err := decodeListenerWake("first-message", "LEGION", payload)
	if err != nil {
		t.Fatalf("decode the kept wake: %v", err)
	}
	encoded, err := json.Marshal(fact)
	if err != nil {
		t.Fatalf("encode the wake fact: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("read the wake fact: %v", err)
	}
	if kept, ok := fields["Kept"].(bool); !ok || !kept {
		t.Fatalf("wake fact = %s, want its kept-message verdict", encoded)
	}
}
