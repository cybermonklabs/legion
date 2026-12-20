//go:build testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/cievents"

// ciRepairWaits are the CI repair's waits: production's (cievents.DefaultWaits), each shortened to
// DISPATCH_TEST_CI_OVERDUE_AFTER where a test process sets it, so an end-to-end test sees an owed
// object read within its window. The production build's twin never shortens them.
func ciRepairWaits(boot bootConfig) cievents.Waits {
	waits := cievents.DefaultWaits
	if after := boot.CIOverdueAfter; after > 0 {
		waits.W, waits.G, waits.GJob = min(waits.W, after), min(waits.G, after), min(waits.GJob, after)
	}
	return waits
}
