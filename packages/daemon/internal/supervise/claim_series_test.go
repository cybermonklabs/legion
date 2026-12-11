package supervise

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
	var harnesses []*harness
	for i, version := range []int{180, 193, 275} {
		c := fixture(StateReady)
		issue := fmt.Sprintf("LEGION-%d", i+1)
		token, err := claim.NewToken("legion", issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		c.Token, c.Issue, c.Tree = token, issue, issue
		c.PluginContract = version
		c.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: c.Token, Incarnation: runtime.SandboxIncarnation("pod", 1), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "pod", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: 1}}
		h := newHarnessOf(t, c)
		harnesses = append(harnesses, h)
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
			if !strings.Contains(body, "\n"+sample+"\n") {
				t.Fatalf("missing %q", sample)
			}
		}
	}
	body := scrapeClaims(r)
	for _, sample := range []string{
		`legion_live_claims{project="TEST",role="implementer",state="ready"} 3`,
		`legion_live_claims{project="TEST",role="implementer",state="working"} 0`,
		`legion_supervisor_machines{project="TEST"} 3`,
	} {
		if !strings.Contains(body, "\n"+sample+"\n") {
			t.Errorf("missing %q", sample)
		}
	}
	check("180", "275")
	h := harnesses[0]
	h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
	h.wantState(StateRetired)
	check("193", "275")
	// Even an inconsistent retired snapshot with a stale locator must be ignored.
	retired := h.m.Claim()
	h.m.mu.Lock()
	h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation("pod", 1), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "pod", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: 1}}
	h.m.claim.PluginContract = 180
	h.m.unlock()
	check("193", "275")
	body = scrapeClaims(r)
	for _, sample := range []string{
		`legion_live_claims{project="TEST",role="implementer",state="ready"} 2`,
		`legion_live_claims{project="TEST",role="implementer",state="retired"} 0`,
		`legion_supervisor_machines{project="TEST"} 3`,
	} {
		if !strings.Contains(body, "\n"+sample+"\n") {
			t.Errorf("missing %q", sample)
		}
	}
	h.m.mu.Lock()
	h.m.claim.Locator = retired.Locator
	h.m.claim.PluginContract = retired.PluginContract
	h.m.unlock()
	h.rt.ScriptResume(fake.SpawnResult{Locator: runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation("pod", 2), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "pod", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: 2}}})
	h.must(RequestRetry{Claim: h.token})
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: 180})
	h.ready()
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
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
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
		if !strings.Contains(body, "\n"+sample+"\n") {
			t.Errorf("missing %q", sample)
		}
	}
}

func TestWakesCountByOutcome(t *testing.T) {
	t.Run("paced and ran", func(t *testing.T) {
		r := claimMetrics(t)
		h := pacedHarness(t, wakeRate)
		h.ctx = metrics.With(h.ctx, r)
		h.m.mu.Lock()
		h.m.ctx = h.ctx
		h.m.mu.Unlock()
		second := h.machineFor(wakeClaim(secondToken, StateQueued))
		h.must(RequestSpawn{Claim: h.token})
		h.mustPostTo(second, RequestSpawn{Claim: secondToken})
		h.clock.Advance(wakeInterval + wakePart)
		second.Wait()
		body := scrapeClaims(r)
		for _, sample := range []string{
			`legion_wakes_total{outcome="paced",project="TEST"} 1`,
			`legion_wakes_total{outcome="ran",project="TEST"} 2`,
		} {
			if !strings.Contains(body, "\n"+sample+"\n") {
				t.Errorf("missing %q", sample)
			}
		}
	})
	t.Run("held", func(t *testing.T) {
		r := claimMetrics(t)
		h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
		h.ctx = metrics.With(h.ctx, r)
		h.m.mu.Lock()
		h.m.ctx = h.ctx
		h.m.mu.Unlock()
		h.must(RequestRetry{Claim: h.token})
		body := scrapeClaims(r)
		if sample := `legion_wakes_total{outcome="held",project="TEST"} 1`; !strings.Contains(body, "\n"+sample+"\n") {
			t.Errorf("missing %q", sample)
		}
	})
}

func TestCountersFollowOwedButNotRefusedClaimWrites(t *testing.T) {
	checkRepair := func(t *testing.T, h *harness, reg *metrics.Registry, want string) {
		t.Helper()
		h.store.fail("PutClaim", nil)
		h.m.mu.Lock()
		if h.m.owedWrite == nil {
			h.m.unlock()
			t.Fatal("the failed write left no repair to exercise")
		}
		h.m.repair(h.ctx)
		owed := h.m.owedWrite != nil
		state := h.m.claim.State
		h.m.unlock()
		if owed || h.store.load(h.token).State != state {
			t.Fatal("the owed claim write was not repaired")
		}
		if !strings.Contains(scrapeClaims(reg), "\n"+want+"\n") {
			t.Fatalf("repair changed the count; want %q", want)
		}
	}
	for _, failure := range []struct {
		name string
		err  error
		want int
	}{{"owed", errBoom, 0}, {"refused", checkRefusal(), 0}} {
		t.Run(failure.name, func(t *testing.T) {
			t.Run("retirement", func(t *testing.T) {
				reg := claimMetrics(t)
				h := newHarness(t)
				h.m.mu.Lock()
				h.m.ctx = metrics.With(h.m.ctx, reg)
				h.m.mu.Unlock()
				h.store.fail("PutClaim", failure.err)
				if err := h.handle(RequestStop{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, failure.err) {
					t.Fatalf("retirement = %v, want %v", err, failure.err)
				}
				want := fmt.Sprintf(`legion_claims_retired_total{project="TEST"} %d`, failure.want)
				if !strings.Contains(scrapeClaims(reg), "\n"+want+"\n") {
					t.Fatalf("missing %q", want)
				}
				if failure.name == "owed" {
					checkRepair(t, h, reg, `legion_claims_retired_total{project="TEST"} 1`)
				}
			})
			t.Run("refused turn", func(t *testing.T) {
				reg := claimMetrics(t)
				h := newHarness(t)
				h.reach(StateReady)
				h.m.mu.Lock()
				h.m.ctx = metrics.With(h.m.ctx, reg)
				h.m.mu.Unlock()
				h.store.fail("PutClaim", failure.err)
				err := h.handle(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1, Refused: true, Message: "refused"})
				if !errors.Is(err, failure.err) {
					t.Fatalf("turn outcome = %v, want %v", err, failure.err)
				}
				want := fmt.Sprintf(`legion_turns_total{outcome="refused",project="TEST",role="implementer"} %d`, failure.want)
				if !strings.Contains(scrapeClaims(reg), "\n"+want+"\n") {
					t.Fatalf("missing %q", want)
				}
				if failure.name == "owed" {
					checkRepair(t, h, reg, `legion_turns_total{outcome="refused",project="TEST",role="implementer"} 1`)
				}
			})
			t.Run("held wake", func(t *testing.T) {
				reg := claimMetrics(t)
				h := windowHarnessOf(t, failedWithinTheHour(failureLimit), true)
				h.m.mu.Lock()
				h.m.ctx = metrics.With(h.m.ctx, reg)
				h.m.mu.Unlock()
				h.store.fail("PutClaim", failure.err)
				h.m.mu.Lock()
				err := h.m.waitOutLaunchFailures(h.ctx, h.clock.Now().Add(time.Hour), "test", false, false)
				h.m.unlock()
				if !errors.Is(err, failure.err) {
					t.Fatalf("held wake = %v, want %v", err, failure.err)
				}
				want := fmt.Sprintf(`legion_wakes_total{outcome="held",project="TEST"} %d`, failure.want)
				if !strings.Contains(scrapeClaims(reg), "\n"+want+"\n") {
					t.Fatalf("missing %q", want)
				}
				if failure.name == "owed" {
					checkRepair(t, h, reg, `legion_wakes_total{outcome="held",project="TEST"} 1`)
				}
			})
		})
	}
}

func TestCountersDropAnOwedWriteWhenItsRepairIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name       string
		newHarness func(*testing.T) *harness
		transition func(*harness) error
		want       string
	}{
		{
			name:       "retirement",
			newHarness: newHarness,
			transition: func(h *harness) error {
				return h.handle(RequestStop{Claim: h.token, By: SuspendedByOperator})
			},
			want: `legion_claims_retired_total{project="TEST"} 1`,
		},
		{
			name:       "refused turn",
			newHarness: func(t *testing.T) *harness { h := newHarness(t); h.reach(StateReady); return h },
			transition: func(h *harness) error {
				return h.handle(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1, Refused: true, Message: "refused"})
			},
			want: `legion_turns_total{outcome="refused",project="TEST",role="implementer"} 1`,
		},
		{
			name:       "held wake",
			newHarness: func(t *testing.T) *harness { return windowHarnessOf(t, failedWithinTheHour(failureLimit), true) },
			transition: func(h *harness) error {
				h.m.mu.Lock()
				err := h.m.waitOutLaunchFailures(h.ctx, h.clock.Now().Add(time.Hour), "test", false, false)
				h.m.unlock()
				return err
			},
			want: `legion_wakes_total{outcome="held",project="TEST"} 1`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.newHarness(t)
			reg := claimMetrics(t)
			h.m.mu.Lock()
			h.m.ctx = metrics.With(h.m.ctx, reg)
			h.m.mu.Unlock()
			h.store.fail("PutClaim", errBoom)
			if err := tc.transition(h); !errors.Is(err, errBoom) {
				t.Fatalf("initial write = %v, want transient failure", err)
			}
			refusal := checkRefusal()
			h.store.fail("PutClaim", refusal)
			h.m.mu.Lock()
			h.m.repair(h.ctx)
			h.m.unlock()
			h.store.fail("PutClaim", nil)
			h.clock.Advance(testProbe)
			if err := tc.transition(h); err != nil {
				t.Fatalf("retry after refused repair = %v", err)
			}
			if !strings.Contains(scrapeClaims(reg), "\n"+tc.want+"\n") {
				t.Fatalf("after refused repair and retry, want %q", tc.want)
			}
		})
	}
}

func TestRetirementCountWaitsForItsDeliveryWrite(t *testing.T) {
	for _, alreadyGone := range []bool{false, true} {
		t.Run(fmt.Sprintf("delivery already gone=%t", alreadyGone), func(t *testing.T) {
			h := updateHarness(t, PodUpdateContract)
			h.launch()
			h.helloWithIdentity()
			h.reach(StateIdle)
			h.openUpdate(testRound, testReasons)
			h.unsentAsk(testRound)
			reg := claimMetrics(t)
			h.m.mu.Lock()
			h.m.ctx = metrics.With(h.m.ctx, reg)
			h.m.mu.Unlock()
			if alreadyGone {
				h.store.mu.Lock()
				delete(h.store.deliveries, h.token)
				h.store.mu.Unlock()
			} else {
				h.store.fail("RetireDelivery", errBoom)
			}
			err := h.handle(RequestStop{Claim: h.token, By: SuspendedByOperator})
			if (alreadyGone && err != nil) || (!alreadyGone && !errors.Is(err, errBoom)) {
				t.Fatalf("retirement = %v", err)
			}
			if !strings.Contains(scrapeClaims(reg), "\n"+`legion_claims_retired_total{project="TEST"} 0`+"\n") {
				t.Fatal("the unfinished retirement was counted")
			}
			h.store.fail("RetireDelivery", nil)
			h.m.mu.Lock()
			h.m.repair(h.ctx)
			owed := h.m.owedWrite != nil
			h.m.unlock()
			if owed || !strings.Contains(scrapeClaims(reg), "\n"+`legion_claims_retired_total{project="TEST"} 1`+"\n") {
				t.Fatal("the repaired retirement was not counted once")
			}
		})
	}
}

func TestRetirementCountFollowsAnOtherDeliveryRepair(t *testing.T) {
	h := updateHarness(t, PodUpdateContract)
	h.launch()
	h.helloWithIdentity()
	h.reach(StateIdle)
	h.openUpdate(testRound, testReasons)
	h.unsentAsk(testRound)
	reg := claimMetrics(t)
	h.m.mu.Lock()
	h.m.ctx = metrics.With(h.m.ctx, reg)
	h.m.mu.Unlock()
	h.store.fail("RetireDelivery", ErrOtherDelivery)
	if err := h.handle(RequestStop{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, ErrOtherDelivery) {
		t.Fatalf("stop = %v, want another delivery", err)
	}
	h.store.fail("RetireDelivery", nil)
	if err := h.handle(RequestStop{Claim: h.token, By: SuspendedByOperator}); err != nil {
		t.Fatalf("retry = %v", err)
	}
	if got := h.store.load(h.token).State; got != StateRetired {
		t.Fatalf("stored state = %s, want retired", got)
	}
	want := `legion_claims_retired_total{project="TEST"} 1`
	if !strings.Contains(scrapeClaims(reg), "\n"+want+"\n") {
		t.Fatalf("a recorded retirement must count once: want %q", want)
	}
}

func TestLandedCountSurvivesUnrelatedRetirementRefusal(t *testing.T) {
	h := newHarness(t)
	h.reach(StateReady)
	reg := claimMetrics(t)
	h.m.mu.Lock()
	h.m.ctx = metrics.With(h.m.ctx, reg)
	h.m.owedWrite = &owedClaimWrite{retire: "an-older-delivery"}
	err := turnOutcome(h.m, h.ctx, RequestTurnOutcome{Claim: h.token, Generation: h.m.claim.Generation, Sequence: 1, Refused: true})
	if err != nil {
		h.m.unlock()
		t.Fatalf("write of refused turn = %v", err)
	}
	if len(h.store.load(h.token).TurnOutcomes) != 1 {
		h.m.unlock()
		t.Fatal("control: the refused turn did not land")
	}
	h.store.fail("RetireDelivery", ErrOtherDelivery)
	h.m.repair(h.ctx)
	refused := h.m.owedWrite == nil && h.m.refusal != nil
	h.m.unlock()
	if !refused {
		t.Fatal("control: the unrelated retirement repair was not refused")
	}
	want := `legion_turns_total{outcome="refused",project="TEST",role="implementer"} 1`
	if !strings.Contains(scrapeClaims(reg), "\n"+want+"\n") {
		t.Fatalf("the landed turn was lost with another write's refused repair: want %q", want)
	}
}
