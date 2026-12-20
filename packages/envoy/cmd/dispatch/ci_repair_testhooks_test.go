//go:build testhooks

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// The testhooks build shortens each CI repair wait to DISPATCH_TEST_CI_OVERDUE_AFTER, as the boot
// settings read it (which refuse it without DISPATCH_TEST_HOOKS=1: settings_local_test.go), and keeps
// production's waits where it is unset. Its twin in the production build (ci_repair_nohooks_test.go)
// holds the other side. Mutant: the testhooks twin ignores the setting (the waits stay 10m and 2m;
// fails).
func TestOnlyTheTestBuildShortensTheOverdueWait(t *testing.T) {
	t.Parallel()
	boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_CI_OVERDUE_AFTER": "2s"})
	if got, want := ciRepairWaits(boot), (cievents.Waits{W: 2 * time.Second, G: 2 * time.Second, GJob: 2 * time.Second}); got != want {
		t.Errorf("the testhooks build's waits with DISPATCH_TEST_CI_OVERDUE_AFTER=2s are %+v, want %+v", got, want)
	}
	if got := ciRepairWaits(resolveWith(t, nil)); got != cievents.DefaultWaits {
		t.Errorf("the testhooks build's waits with the setting unset are %+v, want production's %+v", got, cievents.DefaultWaits)
	}
}
