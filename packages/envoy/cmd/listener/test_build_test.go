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

// promptListenerBinary builds the listener with promptListenerBuildFlags. Tests must not decide
// their verdict by any of their values.
func promptListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, "")
}

// silentCutListenerBinary builds the listener with promptListenerBuildFlags and
// silentCutPingIntervalBuild=250ms. Tests must not decide their verdict by any of their values.
func silentCutListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.silentCutPingIntervalBuild=250ms")
}

// shortGrantBackoffListenerBinary builds the listener with promptListenerBuildFlags and
// a 100 ms wait after a copied bucket's grant refusal. The test waits for the bucket to open,
// not for a span of time.
func shortGrantBackoffListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.copiedBucketNoGrantBackoffBuild=100ms")
}

// shortBudgetListenerBinary builds the listener with promptListenerBuildFlags and
// sendRequestBudgetBuild=350ms, for rows whose request must run out of route budget. Tests must
// not decide their verdict by any of their values.
func shortBudgetListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.sendRequestBudgetBuild=350ms")
}

// heldBoundsListenerBinary builds the listener with promptListenerBuildFlags and with
// storeRequestWaitBuild and sendRequestBudgetBuild at processStoreRequestWait, for rows whose
// control needs a route answered however late a loaded runner's server answers it: no route
// budget, store wait or bound a route scales with its budget (the known-session record's 1 s
// write among them, knownRecordWriteBound) ends a call such a row needs at its production value.
// A refusal that does not wait on the server, such as a missing bucket's, still answers at once.
// Tests must not decide their verdict by any of their values.
func heldBoundsListenerBinary(t testing.TB) string {
	t.Helper()
	wait := processStoreRequestWait.String()
	return listenerTestBinary(t, " -X main.storeRequestWaitBuild="+wait+" -X main.sendRequestBudgetBuild="+wait)
}

// heldRequestWaitListenerBinary builds the listener with promptListenerBuildFlags and with
// sendRequestBudgetBuild at processStoreRequestWait, whose scaled request wait
// (listenerRequestWaitOptions) every bus client takes: a JetStream request the server does not
// answer, a durable bind's lookup among them, waits past every guard that runs the rows, rather
// than ending at the bus's 10 s. It leaves storeRequestWaitBuild unset, so a bound the bus arms
// itself keeps its production value, and one the server answers late still ends at its bound
// before a shutdown's drain finds it in flight; a bucket call whose context names no deadline
// waits that scaled request wait, since it is the jetstream handle's default too
// (bus.WithJetStreamDefaultTimeout). Tests must not decide their verdict by any of its
// values.
func heldRequestWaitListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.sendRequestBudgetBuild="+processStoreRequestWait.String())
}

// heldWindowsListenerBinary builds the listener with promptListenerBuildFlags and with
// laneForwardTimeoutBuild, claimReadTimeoutBuild and sendRequestBudgetBuild at 1000h, far longer
// than any test binary runs and far inside what a time.Duration can hold, for
// TestListenerSIGTERMIsAnOrderedShutdown, which holds a lane forward and a claim read across the
// signal. Tests must not decide their verdict by any of their values.
func heldWindowsListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.laneForwardTimeoutBuild=1000h -X main.claimReadTimeoutBuild=1000h -X main.sendRequestBudgetBuild=1000h")
}

// fastHealthHeldWindowsListenerBinary retains the held route windows while making the monitor
// tick promptly; the test judges the probe results, not the duration between them.
func fastHealthHeldWindowsListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.laneForwardTimeoutBuild=1000h -X main.claimReadTimeoutBuild=1000h -X main.sendRequestBudgetBuild=1000h -X main.selfHealthIntervalBuild=250ms")
}
