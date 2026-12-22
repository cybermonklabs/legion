package cipherclient

import "time"

// StretchTimeoutsForTest raises the bound of each call this package makes to the broker
// (callTimeout, the HTTP client HTTPClient answers) and of each trade (tradeTimeout) to at least d.
// Only agent-secrets' test-only build calls it (cmd/cipher's backoff_test_hook.go, build tag
// cipher_test_backoff), before the program asks anything, where a test sets
// AGENT_SECRETS_TEST_PEER_PATIENCE: such a test runs its stand-in broker inside its own process,
// which a loaded machine can leave unscheduled, so the test gives the child a budget it chose. A
// deployment's build has no caller, and this package's own tests read the production bounds.
func StretchTimeoutsForTest(d time.Duration) {
	callTimeout = max(callTimeout, d)
	tradeTimeout = max(tradeTimeout, d)
}
