package delivery

import (
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/oplimit"
)

func TestOperatingLimitsMatchesEachOwningConstant(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"attributionCandidateBound": strconv.Itoa(attributionCandidateBound),
		"intakeHoldTTL":             intakeHoldTTL.String(),
		"intakeHoldRenew":           intakeHoldRenew.String(),
		"durableBindInterval":       durableBindInterval.String(),
	}
	for _, row := range oplimit.All() {
		if row.Package != "internal/dispatch/delivery" {
			continue
		}
		if value, ok := want[row.Name]; !ok || row.Value != value {
			t.Errorf("delivery limit %q = %q, want %q", row.Name, row.Value, value)
		}
		delete(want, row.Name)
	}
	for name := range want {
		t.Errorf("missing delivery limit %q", name)
	}
}
