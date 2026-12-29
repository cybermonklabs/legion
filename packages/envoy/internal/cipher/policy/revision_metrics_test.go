package policy_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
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
