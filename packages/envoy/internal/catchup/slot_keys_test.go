package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
)

// The slot keys are q.0 to q.71 in their decimal form, and no other key is taken for one.
func TestParseRateSlotKeyTakesOnlyTheSeventyTwoSlots(t *testing.T) {
	for key, want := range map[string]int{"q.0": 0, "q.71": 71} {
		if slot, ok := catchup.ParseRateSlotKey(key); !ok || slot != want {
			t.Errorf("ParseRateSlotKey(%q) = %d, %v, want %d, true", key, slot, ok, want)
		}
	}
	for _, key := range []string{"q.72", "q.07", "q.-1", "q.", "qx.1", "q.+1", "q.1.2", "h.sync"} {
		if slot, ok := catchup.ParseRateSlotKey(key); ok {
			t.Errorf("ParseRateSlotKey(%q) = %d, true, want no slot", key, slot)
		}
	}
}
