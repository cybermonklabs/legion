//go:build !testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/cievents"

// ciRepairWaits are production's CI repair waits (cievents.DefaultWaits), whatever a test setting
// says: the production build shortens no wait of the repair.
func ciRepairWaits(bootConfig) cievents.Waits { return cievents.DefaultWaits }
