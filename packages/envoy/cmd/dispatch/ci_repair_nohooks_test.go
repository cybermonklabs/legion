//go:build !testhooks

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// The production build repairs at production's waits, and refuses DISPATCH_TEST_CI_OVERDUE_AFTER as it
// refuses each test setting (production_build_test.go). Mutant: a shorter wait in the production twin.
func TestOnlyTheTestBuildShortensTheOverdueWait(t *testing.T) {
	t.Parallel()
	if got := ciRepairWaits(resolveWith(t, nil)); got != cievents.DefaultWaits {
		t.Errorf("the production build's waits are %+v, want production's %+v", got, cievents.DefaultWaits)
	}
	if cievents.DefaultWaits != (cievents.Waits{W: 10 * time.Minute, G: 2 * time.Minute, GJob: 2 * time.Minute}) {
		t.Errorf("production's waits are %+v, want W 10m, G 2m and GJob 2m", cievents.DefaultWaits)
	}
}
