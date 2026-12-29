package api_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

func TestHoldReaderSharesTheOperatorAuthenticationLimit(t *testing.T) {
	rig := newHoldRig(t)
	issuer, key := rig.withGoogleReader()
	rig.deps.AccountLimit = &ratelimit.Limit{Every: time.Hour, Burst: 1}
	rig.restart()
	token := issuer.Mint(t, key, holdReaderClaims(issuer))
	rig.do(http.MethodGet, "/v1/nats-hold", token, nil).require(t, "first reader request", http.StatusNotFound, "no_row")
	got := bearerCall(t, rig.url, http.MethodGet, "/v1/nats-hold", rig.operator())
	if got.status != http.StatusTooManyRequests || got.header.Get("Retry-After") == "" {
		t.Fatalf("operator after reader exhausted shared bucket = %d %s, want 429 with Retry-After", got.status, got.body)
	}
	rig.restart()
	rig.do(http.MethodGet, "/v1/nats-hold", rig.operator(), nil).require(t, "first operator request", http.StatusNotFound, "no_row")
	got = bearerCall(t, rig.url, http.MethodGet, "/v1/nats-hold", token)
	if got.status != http.StatusTooManyRequests || got.header.Get("Retry-After") == "" {
		t.Fatalf("reader after operator exhausted shared bucket = %d %s, want 429 with Retry-After", got.status, got.body)
	}
}
