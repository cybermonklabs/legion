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
	const keptDeliveryID = "original-kept-delivery"
	const reportID = "different-listener-wake-event"
	for _, kept := range []bool{true, false} {
		payload := fmt.Sprintf(`{"kind":"role_message","role":%q,"kept":%t,"keptDeliveryId":%q,"at":%d}`, role, kept, keptDeliveryID, time.Now().UnixMilli())
		fact, err := decodeListenerWake(reportID, "LEGION", payload)
		if err != nil {
			t.Fatalf("decode the wake report %s: %v", payload, err)
		}
		wantID := ""
		if kept {
			wantID = keptDeliveryID
		}
		if wake, ok := fact.(ListenerWake); !ok || wake.Kept != kept || wake.Role != role || wake.Report != reportID || wake.KeptDeliveryID != wantID {
			t.Fatalf("wake fact of %s = %#v, want role %s, kept %t, delivery %q and report %q", payload, fact, role, kept, wantID, reportID)
		}
	}
}
