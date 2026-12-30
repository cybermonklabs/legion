//go:build testhooks

package main

import (
	"fmt"
	"strconv"

	"github.com/sjawhar/envoy/clock"
)

const testHoldSweepDivisorSetting = "DISPATCH_TEST_HOLD_BOUND_DIVISOR"

func skipHoldSweepDivisorLookup(name string, env settingValues) bool {
	return name == testHoldSweepDivisorSetting && env.get("DISPATCH_TEST_HOOKS") != "1"
}

func collectHoldSweepTiming(env settingValues, boot *bootConfig, problems *settingProblems) {
	if env.get("DISPATCH_TEST_HOOKS") != "1" || boot.MaintenanceSweepInterval > 0 {
		return
	}
	raw := env.get(testHoldSweepDivisorSetting)
	if raw == "" {
		return
	}
	divisor, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || divisor < 2 {
		problems.invalid(testHoldSweepDivisorSetting, fmt.Errorf("%s must be an integer from 2 to 65535", testHoldSweepDivisorSetting))
		return
	}
	boot.maintenanceSweepTimingScale = clock.DurationScale(divisor)
}
