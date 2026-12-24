package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

const promptListenerBuildFlags = "-X main.promptReconnectBuild=1 -X main.durableBindIntervalBuild=100ms" +
	" -X main.discoveryRetrySpacingBuild=10ms -X main.discoveryRetryFirstBuild=20ms -X main.ciSummaryTickBuild=10ms"

func listenerTestBinary(t testing.TB, extraFlags string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", promptListenerBuildFlags + extraFlags},
	})
}

// shortPullListenerBinary builds the listener with an L of 10 s (sessionPullExpiresBuild) and no
// other test variable, for a rig of listener processes that waits a fixed 20 s for a frame after a
// move between them: a fence of the move's restart holds delivery for about L + 5 s plus its
// confirmation, so it fits inside that wait with this L and not with the deployed 30 s.
func shortPullListenerBinary(t testing.TB) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", "-X main.sessionPullExpiresBuild=10s"},
	})
}

func promptListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, "")
}

func silentCutListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.silentCutPingIntervalBuild=250ms")
}

func shortGrantBackoffListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.copiedBucketNoGrantBackoffBuild=100ms")
}

func shortBudgetListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.sendRequestBudgetBuild=350ms")
}

func heldBoundsListenerBinary(t testing.TB) string {
	t.Helper()
	wait := processStoreRequestWait.String()
	return listenerTestBinary(t, " -X main.storeRequestWaitBuild="+wait+" -X main.sendRequestBudgetBuild="+wait)
}

func heldRequestWaitListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.sendRequestBudgetBuild="+processStoreRequestWait.String())
}

func heldWindowsListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.laneForwardTimeoutBuild=1000h -X main.claimReadTimeoutBuild=1000h -X main.sendRequestBudgetBuild=1000h")
}

func fastHealthHeldWindowsListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.laneForwardTimeoutBuild=1000h -X main.claimReadTimeoutBuild=1000h -X main.sendRequestBudgetBuild=1000h -X main.selfHealthIntervalBuild=250ms")
}
