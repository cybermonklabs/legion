//go:build !testhooks

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// The production build keeps production's CI repair waits whatever DISPATCH_TEST_CI_OVERDUE_AFTER
// says. Its twin in the testhooks build (ci_repair_testhooks_test.go) holds the other side. Mutant:
// the production twin reads the setting (its waits shorten to 2s; fails).
func TestOnlyTheTestBuildShortensTheOverdueWait(t *testing.T) {
	t.Parallel()
	boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_OVERDUE_AFTER": "2s"})
	if got := ciRepairWaits(boot); got != cievents.DefaultWaits {
		t.Errorf("the production build's waits with DISPATCH_TEST_CI_OVERDUE_AFTER=2s are %+v, want production's %+v", got, cievents.DefaultWaits)
	}
	if cievents.DefaultWaits != (cievents.Waits{W: 10 * time.Minute, G: 2 * time.Minute, GJob: 2 * time.Minute}) {
		t.Errorf("production's waits are %+v, want W 10m, G 2m and GJob 2m", cievents.DefaultWaits)
	}
}
