//go:build testhooks

package main

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
)

func TestTheTestBuildShortensTheOverdueWait(t *testing.T) {
	t.Parallel()
	boot := resolveWith(t, map[string]string{"DISPATCH_TEST_CI_OVERDUE_AFTER": "2s"})
	if got, want := boot.ciRepairWaits(), (cievents.Waits{W: 2 * time.Second, G: 2 * time.Second, GJob: 2 * time.Second}); got != want {
		t.Errorf("the testhooks build's waits with DISPATCH_TEST_CI_OVERDUE_AFTER=2s are %+v, want %+v", got, want)
	}
	if got := resolveWith(t, nil).ciRepairWaits(); got != cievents.DefaultWaits {
		t.Errorf("the testhooks build's waits with the setting unset are %+v, want production's %+v", got, cievents.DefaultWaits)
	}
}
