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
