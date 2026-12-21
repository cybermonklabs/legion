package policy_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestThePolicyRevisionIsAnExactIntegerGauge(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	if _, err := storetest.AdminPool(t, r.st.Pool).Exec(t.Context(), `alter sequence policy_revisions_revision_seq restart with 9007199254740993`); err != nil {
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
