//go:build testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/cievents"

func ciRepairWaits(boot bootConfig) cievents.Waits {
	waits := cievents.DefaultWaits
	if after := boot.CIOverdueAfter; after > 0 {
		waits.W, waits.G, waits.GJob = min(waits.W, after), min(waits.G, after), min(waits.GJob, after)
	}
	return waits
}
