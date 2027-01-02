package policy_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/metrics"
)

// If this test fails because it is brittle, delete it.
func TestThePolicyRevisionIsAnExactIntegerGauge(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	if _, err := r.st.Pool.Exec(t.Context(), `alter sequence policy_revisions_revision_seq restart with 9007199254740993`); err != nil {
		t.Fatal(err)
	}
	current := r.current()
	registry := metrics.New()
	policy.NewPolicyGauges(registry, current)
	text := string(registry.Text("broker_policy_revision"))
	want := strconv.FormatInt(current.Get().Head.Revision, 10)
	if !strings.Contains(text, "broker_policy_revision "+want+"\n") {
		t.Fatalf("gauge=%q, want exact revision %s", text, want)
	}
}

func TestThePolicysAgeIsReadBesideAFullPool(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	registry := metrics.New()
	policy.NewPolicyGauges(registry, r.current())
	for range r.st.Pool.Config().MaxConns {
		held, err := r.st.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer held.Release()
	}
	r.clock.Advance(90 * time.Second)
	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if text := scrape.Body.String(); !strings.Contains(text, "\nbroker_policy_age_seconds 90\n") {
		t.Errorf("GET /metrics, while the shared pool has no connection free and the policy is 90 seconds old, answers %d:\n%s", scrape.Code, text)
	}
}
