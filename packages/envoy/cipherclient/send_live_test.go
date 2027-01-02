//go:build credentiallive

package cipherclient_test

import "testing"

// TestLiveSend trades this environment's broker identity once and sends one message through the
// listener that ENVOY_URL names. CIPHERCLIENT_LIVE_EXPECT=refused instead passes when the trade is
// refused because the device login ended.
func TestLiveSend(t *testing.T) { liveProbeSend(t) }
