package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// TestReaderOffWithoutTokenFile drives the REAL compiled binary as cipherd runs until the broker
// cutover's step B8 gives it a cipher entry: with no BROKER_CIPHER_NATS_TOKEN_FILE, and with
// BROKER_GITHUB_FRESH_LIMIT set as the deployment sets it on both brokers, it runs no GitHub event
// reader, and its boot log says so in one line at INFO, state off, with the limit it read and a
// detail that names the setting it lacks.
func TestReaderOffWithoutTokenFile(t *testing.T) {
	t.Parallel()
	broker := startBroker(t, brokerOptions{Env: append(refusedSecretEnv(t, storetest.URL(t)), "BROKER_GITHUB_FRESH_LIMIT=4m")})
	broker.AwaitRecord(t, gitHubEventReaderMessage, nil)
	lines := recordsWith(broker.Log(), gitHubEventReaderMessage, nil)
	if len(lines) != 1 {
		t.Fatalf("the broker logged %d %q lines, want one:\n%s", len(lines), gitHubEventReaderMessage, broker.Log())
	}
	if want := map[string]any{"severity": "INFO", "state": "off", "limit": "4m0s"}; !carries(lines[0], want) {
		t.Fatalf("the %q line is %v; want it to carry %v", gitHubEventReaderMessage, lines[0], want)
	}
	if detail, _ := lines[0]["detail"].(string); !strings.Contains(detail, "BROKER_CIPHER_NATS_TOKEN_FILE") {
		t.Fatalf("the %q line's detail is %q; want it to name BROKER_CIPHER_NATS_TOKEN_FILE", gitHubEventReaderMessage, detail)
	}
}
