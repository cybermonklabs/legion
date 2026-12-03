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

// shortBudgetListenerBinary builds the listener with promptListenerBuildFlags and
// sendRequestBudgetBuild=350ms, for rows whose request must run out of route budget. Tests must
// not decide their verdict by any of their values.
func shortBudgetListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.sendRequestBudgetBuild=350ms")
}

// heldWindowsListenerBinary builds the listener with promptListenerBuildFlags and with
// laneForwardTimeoutBuild, claimReadTimeoutBuild and sendRequestBudgetBuild at 1000h: far
// longer than any test binary runs, and far inside what a time.Duration, or a time that far on,
// can hold.
// TestListenerSIGTERMIsAnOrderedShutdown holds a role lane forward and a session relay's claim
// read across the signal, and with these windows neither can end inside a step the test holds,
// however slowly a loaded machine runs the listener, so only the shutdown ends them: the forward
// once the test releases it, after the lane's drain closed the lane's connection, and the claim
// read when the shutdown stops the relay. laneForwardTimeoutBuild is the window of the drain's
// wait for that forward too (roleLane.drain), and claimReadTimeoutBuild bounds the role lane's
// direct get of each message's claim (roleLaneClaims.RoleClaim) too, so that read does not end
// 2 s into a step the test waits on. With sendRequestBudgetBuild at 1000h, the setup routes'
// (/v1/interests/subscribe and /v1/roles/set) budgets and the bounds they take through
// sendRequestBound, and the HTTP server's write timeout, outlast the test binary too, so neither
// the registration nor the claim of the test's setup ends on one of them. The longer budget also
// lengthens, by the same factor, the wait nats.go gives each JetStream request of the JetStream
// contexts the bus opens for the listener's bus clients (listenerRequestWaitOptions); a bucket
// call through a context a package opened with a MaxWait of its own, the store's and the session
// registry's among them, keeps its 10 s. Tests must not decide their verdict by any of their
// values.
func heldWindowsListenerBinary(t testing.TB) string {
	t.Helper()
	return listenerTestBinary(t, " -X main.laneForwardTimeoutBuild=1000h -X main.claimReadTimeoutBuild=1000h -X main.sendRequestBudgetBuild=1000h")
}
