package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

const promptListenerBuildFlags = "-X main.promptReconnectBuild=1 -X main.durableBindIntervalBuild=100ms"

func listenerTestBinary(t testing.TB, extraFlags string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", promptListenerBuildFlags + extraFlags},
	})
}

// promptListenerBinary builds the listener with promptReconnectBuild=1 and
// durableBindIntervalBuild=100ms. Tests must not decide their verdict by either value.
func promptListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, "")
}

// silentCutListenerBinary builds the listener with promptReconnectBuild=1,
// durableBindIntervalBuild=100ms and silentCutPingIntervalBuild=250ms. Tests must not decide
// their verdict by these values.
func silentCutListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.silentCutPingIntervalBuild=250ms")
}

// jetStreamWaitListenerBinary builds the listener with promptReconnectBuild=1,
// durableBindIntervalBuild=100ms and jetStreamWaitBuild=650ms. Tests must not decide their
// verdict by these values.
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
