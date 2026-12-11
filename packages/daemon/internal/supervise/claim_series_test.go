package supervise

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func claimMetrics(t *testing.T) *metrics.Registry {
	t.Helper()
	return metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Roles: []string{"implementer"}, ClaimStates: []string{"queued", "ready", "working", "idle", "retired"}})
}

func scrapeClaims(r *metrics.Registry) string {
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	return w.Body.String()
}

func TestLivePluginContractGaugesFollowTheLiveClaims(t *testing.T) {
	r := claimMetrics(t)
	var machines []*Machine
	for _, version := range []int{180, 193, 275} {
		c := fixture(StateReady)
		c.PluginContract = version
		c.Locator = &runtime.Locator{Sandbox: &runtime.SandboxLocator{PodUID: "pod"}}
		h := newHarnessOf(t, c)
		machines = append(machines, h.m)
	}
	r.RegisterClaims(ClaimSeries(func() []*Machine { return machines }))
	machines[0].mu.Lock()
	done := make(chan string, 1)
	go func() { done <- scrapeClaims(r) }()
	select {
	case <-done:
	case <-testwait.Context(t).Done():
		machines[0].mu.Unlock()
		t.Fatal("a scrape waited for a machine lock")
	}
	machines[0].mu.Unlock()
	check := func(min, max string) {
		t.Helper()
		body := scrapeClaims(r)
		for _, sample := range []string{`legion_live_claim_plugin_contract_min{project="TEST"} ` + min, `legion_live_claim_plugin_contract_max{project="TEST"} ` + max} {
			if !strings.Contains(body, sample) { t.Fatalf("missing %q", sample) }
		}
	}
	body := scrapeClaims(r)
	for _, sample := range []string{
		`legion_live_claims{project="TEST",role="implementer",state="ready"} 3`,
		`legion_live_claims{project="TEST",role="implementer",state="working"} 0`,
		`legion_supervisor_machines{project="TEST"} 3`,
	} {
		if !strings.Contains(body, sample) { t.Errorf("missing %q", sample) }
	}
	check("180", "275")
	machines[0].mu.Lock()
	machines[0].claim.State = StateRetired
	machines[0].unlock()
	check("193", "275")
	machines[0].mu.Lock()
	machines[0].claim.State = StateReady
	machines[0].unlock()
	check("180", "275")
	for _, m := range machines {
		m.mu.Lock()
		m.claim.PluginContract = 0
		m.unlock()
	}
	if body := scrapeClaims(r); strings.Contains(body, "legion_live_claim_plugin_contract_min{") || strings.Contains(body, "legion_live_claim_plugin_contract_max{") {
		t.Fatal("a claim without a contract supplied a contract sample")
	}
}

func TestTurnsCountByRoleAndOutcome(t *testing.T) {
	r := claimMetrics(t)
	h := newBareHarness(t)
	h.ctx = metrics.With(h.ctx, r)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil { t.Fatal(err) }
	h.start(c)
	r.RegisterClaims(ClaimSeries(func() []*Machine { return []*Machine{h.m} }))
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	if body := scrapeClaims(r); !strings.Contains(body, `legion_turns_active{project="TEST"} 1`) {
		t.Fatal("the open turn was not counted")
	}
	h.clock.Advance(2 * time.Second)
	h.must(StreamTurnEnd{Claim: testToken})
	h.report(1, true, "refused")
	h.report(1, true, "refused")
	h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})
	body := scrapeClaims(r)
	for _, sample := range []string{
		`legion_turns_total{outcome="ended",project="TEST",role="implementer"} 1`,
		`legion_turns_total{outcome="refused",project="TEST",role="implementer"} 1`,
		`legion_turn_seconds_sum{project="TEST",role="implementer"} 2`,
		`legion_turn_seconds_count{project="TEST",role="implementer"} 1`,
		`legion_turns_active{project="TEST"} 0`,
		`legion_claims_retired_total{project="TEST"} 1`,
	} {
		if !strings.Contains(body, sample) { t.Errorf("missing %q", sample) }
	}
}
