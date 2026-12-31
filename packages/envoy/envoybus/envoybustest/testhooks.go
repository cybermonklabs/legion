//go:build testhooks

package envoybustest

import "github.com/cybermonklabs/legion/packages/envoy/internal/bus"

func HoldFirstConnectForTest(gate <-chan struct{}) (restore func()) {
	return bus.HoldFirstConnectForTest(gate)
}

func AfterSeverResetForTest(reset func()) (restore func()) {
	return bus.AfterSeverResetForTest(reset)
}
