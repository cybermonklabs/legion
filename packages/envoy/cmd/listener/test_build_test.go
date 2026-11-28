package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// promptListenerBuildFlags are the test-build variables every test build of the listener takes:
// a prompt reconnect, a 100 ms startup bind interval, a discovery retry of a failed identity token
// issuer within milliseconds (10 ms spacing, a 20 ms first wait in the background loop), and a
// 10 ms CI summary tick. Each shortens a wait the child would otherwise spend on its own clock, and
// changes nothing a test reads: the discovery timings act only where the test sets an issuer, and
// the tick only where it mounts the GitHub route. They are one flag list, so each test binary
// links this build once, whichever rows ask for it.
const promptListenerBuildFlags = "-X main.promptReconnectBuild=1 -X main.durableBindIntervalBuild=100ms" +
	" -X main.discoveryRetrySpacingBuild=10ms -X main.discoveryRetryFirstBuild=20ms -X main.ciSummaryTickBuild=10ms"

func listenerTestBinary(t testing.TB, extraFlags string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", promptListenerBuildFlags + extraFlags},
	})
}

// promptListenerBinary builds the listener with promptListenerBuildFlags: promptReconnectBuild=1,
// durableBindIntervalBuild=100ms, discoveryRetrySpacingBuild=10ms, discoveryRetryFirstBuild=20ms
// and ciSummaryTickBuild=10ms. Tests must not decide their verdict by any of these values.
func promptListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, "")
}

// jetStreamWaitListenerBinary builds the listener with promptListenerBuildFlags and
// jetStreamWaitBuild=650ms. Tests must not decide their verdict by these values.
func jetStreamWaitListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.jetStreamWaitBuild=650ms")
}

// shortBudgetListenerBinary is only for rows whose request must run out of route budget.
// Its reconnect is also prompt; no verdict depends on either shortened duration.
func shortBudgetListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.sendRequestBudgetBuild=350ms")
}
