package intake

import (
	"fmt"
	"testing"
	"time"
)

// TestAListenerWakeRetainsTheStoredMessageVerdict holds that the listener's kept mark on a wake
// report (its kept field) reaches the wake fact (ListenerWake.Kept), which a first message's start
// is queued on.
func TestAListenerWakeRetainsTheStoredMessageVerdict(t *testing.T) {
	t.Parallel()
	const role = "legion-legion-legion-208-tester"
	for _, kept := range []bool{true, false} {
		payload := fmt.Sprintf(`{"kind":"role_message","role":%q,"kept":%t,"at":%d}`, role, kept, time.Now().UnixMilli())
		fact, err := decodeListenerWake("first-message", "LEGION", payload)
		if err != nil {
			t.Fatalf("decode the wake report %s: %v", payload, err)
		}
		if wake, ok := fact.(ListenerWake); !ok || wake.Kept != kept || wake.Role != role {
			t.Fatalf("wake fact of %s = %#v, want a ListenerWake of %s kept %t", payload, fact, role, kept)
		}
	}
}
