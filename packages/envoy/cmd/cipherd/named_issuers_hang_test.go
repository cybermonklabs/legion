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
// final refusal. The API account route ends before a discovery read does. Check the response
// after boot's failed read and while a new discovery read is under way. A token of A controls
// for the route being available.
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
	bootReads := b.DiscoveryRequests()
	if bootReads == 0 {
		t.Fatal("the broker did not try to read issuer B at boot")
	}
	deadline := time.Now().Add(25 * time.Second)
	for call := 1; time.Now().Before(deadline); call++ {
		reads := b.DiscoveryRequests()
		sent := time.Now()
		if got := client.pending(clusterToken(t, b, bKey, namedCaller, "")); !got.unavailable() {
			t.Fatalf("B's token on GET /v1/pending, call %d, answered %s after %s, want 503 %s with Retry-After: the broker had not read B's discovery document",
				call, got, time.Since(sent).Round(time.Millisecond), issuerUnavailable)
		}
		// Count on entry, not after the answer: the test must ask the route after
		// the issuer has received another discovery request that it has not answered.
		if reads > bootReads {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("issuer B had no new discovery read before the test's deadline (%d at boot, %d now)", bootReads, b.DiscoveryRequests())
}
