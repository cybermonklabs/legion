package api

import (
	"testing"

	"github.com/sjawhar/envoy/oplimit"
)

func TestOperatingLimitsMatchesEachOwningConstant(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"IndexBuildOverdueAfter": IndexBuildOverdueAfter.String(),
		"IndexBuildOverdueEvery": IndexBuildOverdueEvery.String(),
	}
	for _, row := range oplimit.All() {
		if row.Package != "internal/dispatch/api" {
			continue
		}
		if value, ok := want[row.Name]; !ok || row.Value != value {
			t.Errorf("api limit %q = %q, want %q", row.Name, row.Value, value)
		}
		delete(want, row.Name)
	}
	for name := range want {
		t.Errorf("missing api limit %q", name)
	}
}
