package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

// TestATokenOfAnIssuerWhoseDiscoveryHangsIsAnswered503: B's control plane takes each connection
// and answers none (oidctest's HoldDiscovery), so every read of B's discovery document runs to its
// 10-second bound and fails. While the broker cannot read B, a token of B is answered 503
// ISSUER_UNAVAILABLE with Retry-After, never a 4xx the daemon or Dispatch's server takes for a
// final refusal, also on a route whose own bound ends before a read of B does: an API account
// route, bounded at 4 seconds (wire.RelayedDeadline). A token of B sent once a second for 25
// seconds meets the 5-second spacing after a failed read and the reads under way, which the
// background read and the tokens themselves start, alike. The control is a token of A on the same
// route, which passes throughout.
func TestATokenOfAnIssuerWhoseDiscoveryHangsIsAnswered503(t *testing.T) {
	t.Parallel()
	a, b := oidctest.New(t), oidctest.New(t)
	aKey, bKey := a.PublishKey(t, "a-key"), b.PublishKey(t, "b-key")
	b.HoldDiscovery(t)
	broker := startBroker(t, brokerOptions{Env: namedIssuersEnv(t, storetest.URL(t), bothIssuers(a, b),
		"BROKER_API_ACCOUNTS=dispatch="+namedCaller+"=a,b",
	)})
	client := namedClient{t: t, base: "http://" + broker.Addr}

	if got := client.pending(clusterToken(t, a, aKey, namedCaller, "")); got.status != http.StatusOK {
		t.Fatalf("the control, A's token on GET /v1/pending, answered %s, want 200", got)
	}
	deadline := time.Now().Add(25 * time.Second)
	for call := 1; time.Now().Before(deadline); call++ {
		sent := time.Now()
		if got := client.pending(clusterToken(t, b, bKey, namedCaller, "")); !got.unavailable() {
			t.Fatalf("B's token on GET /v1/pending, call %d, answered %s after %s, want 503 %s with Retry-After: the broker had not read B's discovery document",
				call, got, time.Since(sent).Round(time.Millisecond), issuerUnavailable)
		}
		time.Sleep(time.Second)
	}
}
