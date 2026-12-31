package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
)

const promptListenerBuildFlags = "-X main.publishBusCallLinesBuild=1" +
	" -X main.discoveryRetrySpacingBuild=10ms -X main.discoveryRetryFirstBuild=20ms -X main.ciSummaryTickBuild=10ms" +
	" -X main.webhookRedeliveryIntervalBuild=250ms"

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

func silentCutListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.silentCutPingIntervalBuild=250ms")
}

func heldInterestScanListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.interestScanIdleBuild=1000h")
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

const relayFixtureBuildFlags = " -X main.brokerTokenGiveUpBuild=none" +
	" -X main.relaySocketCheckWaitBuild=none -X main.relaySocketPongFloorBuild=2h0m0s" +
	" -X main.relaySocketCloseGraceBuild=2h0m0s -X main.relaySocketFlushWaitBuild=2h0m0s" +
	" -X main.relayReceiptWaitBuild=2h0m0s -X main.relaySocketWriteWaitBuild=2h0m0s" +
	" -X main.storeRequestWaitBuild=2h0m0s -X main.sendRequestBudgetBuild=2h0m0s" +
	" -X main.sessionAckWaitBuild=2h0m0s"

func relayFixtureListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, relayFixtureBuildFlags)
}

func observedRelayListenerBinary(t testing.TB) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "envoy-listener",
		Flags: []string{"-tags", listenertest.ObservationTag, "-ldflags",
			"-X main.relaySocketCheckBuild=1s -X main.relayLifecycleBuild=controlled" + relayFixtureBuildFlags},
	})
}
