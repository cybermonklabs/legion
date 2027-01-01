//go:build testhooks

package testserver

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"

type LegionTestOptions struct {
	AfterFenceCheck, AfterFenceGate, AfterRaiseGate func()
}

func legionTestServed(options LegionTestOptions, served *api.ServerForTest) {
	served.Hooks.AfterFenceCheck, served.FenceStepHooks.AfterGate, served.FenceRaiseHooks.AfterGate = options.AfterFenceCheck, options.AfterFenceGate, options.AfterRaiseGate
}
