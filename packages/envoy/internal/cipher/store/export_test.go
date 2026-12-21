package store

import (
	"testing"
	"time"
)

// SetSlackLoginChainIdleBound sets the idle-in-transaction bound of a Slack login chain's
// transaction to d until t ends. A test that calls it must not run beside another that uses a
// chain.
func SetSlackLoginChainIdleBound(t testing.TB, d time.Duration) {
	t.Helper()
	was := slackLoginChainIdleBound
	slackLoginChainIdleBound = d
	t.Cleanup(func() { slackLoginChainIdleBound = was })
}

// SlackLoginRefreshInFlight is how long a claimed refresh counts as in flight.
func SlackLoginRefreshInFlight() time.Duration { return slackLoginRefreshInFlight }

// OnSlackLoginWait makes waited run each time a use waits for another use's refresh, until t ends.
// A test that calls it must not run beside another that uses a chain.
func OnSlackLoginWait(t testing.TB, waited func()) {
	t.Helper()
	slackLoginWaited = waited
	t.Cleanup(func() { slackLoginWaited = nil })
}
