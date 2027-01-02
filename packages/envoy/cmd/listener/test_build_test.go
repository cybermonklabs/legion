package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

const promptListenerBuildFlags = "-X main.discoveryRetrySpacingBuild=10ms -X main.discoveryRetryFirstBuild=20ms -X main.ciSummaryTickBuild=10ms"

const heldStoreRequestWait = 2 * time.Hour

func listenerTestBinary(t testing.TB, extraFlags string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name:  "envoy-listener",
		Flags: []string{"-ldflags", promptListenerBuildFlags + extraFlags},
	})
}

func promptListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, "")
}

func armedListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.identityGiveUpBuild=none")
}

func shortGrantBackoffListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.copiedBucketNoGrantBackoffBuild=100ms")
}

func heldStoreRequestsListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.storeRequestWaitBuild="+heldStoreRequestWait.String())
}

func fastHealthListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.selfHealthIntervalBuild=250ms")
}

func silentCutListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.silentCutPingIntervalBuild=250ms")
}
