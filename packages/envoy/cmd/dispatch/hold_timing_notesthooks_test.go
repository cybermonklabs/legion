//go:build !testhooks

package main

import (
	"testing"
	"time"
)

func TestDeployedDispatchDoesNotReadTheHoldTestDivisor(t *testing.T) {
	t.Parallel()
	looked := false
	env := readSettings(func(name string) (string, bool) {
		switch name {
		case "DISPATCH_TEST_HOOKS":
			return "1", true
		case holdBoundDivisorEnv:
			looked = true
			return "4", true
		default:
			return "", false
		}
	})
	boot := bootConfig{TestHooksEnabled: true}
	collectHoldSweepTiming(env, &boot, &settingProblems{})
	if looked || boot.HoldTimingScale != 0 || boot.maintenanceSweepInterval() != time.Minute {
		t.Fatalf("untagged build: read divisor=%v, hold scale=%d, sweep=%s; want no read, zero scale and 1m sweep",
			looked, boot.HoldTimingScale, boot.maintenanceSweepInterval())
	}
}
