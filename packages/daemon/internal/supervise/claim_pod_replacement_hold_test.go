package supervise

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestAReplacementHoldOutlastsTheEndOfTheTurnAndARestart(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"prepared", "the turn has ended"} {
		t.Run(stage, func(t *testing.T) {
			h := newHarness(t)
			h.inPod(testRoundPod)
			h.openUpdate(testRound, testReasons)
			h.must(StreamTurnStart{Claim: h.token})
			ended := h.locator()
			if err := h.m.HoldForPodReplacement(h.ctx, testRound, *h.claim().UpdateOpenedAt, ended.Incarnation, "replacement-1"); err != nil {
				t.Fatal(err)
			}
			if stage == "the turn has ended" {
				h.must(StreamTurnEnd{Claim: h.token})
			}
			h.restart()
			h.must(StreamTurnEnd{Claim: h.token})
			h.must(PodUpdateEnded{Claim: h.token, Round: testRound})
			if c := h.claim(); !c.PodReplacement.Matches(c.Locator) || c.Locator.Incarnation != ended.Incarnation {
				t.Fatalf("after the restart the claim holds %+v over %+v, want the hold of the process that the replacement ends", c.PodReplacement, c.Locator)
			}
			h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 2)})
			h.observeDisplaced(runtime.Gone)
			h.relaunched()
			h.wantBudgets(Budgets{})
			if hold := h.store.load(h.token).PodReplacement; hold != (PodReplacementHold{}) {
				t.Fatalf("the relaunched claim keeps the hold %+v", hold)
			}
		})
	}
}

func TestAReplacementHoldSurvivesARefusedDeparture(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.inPod(testRoundPod)
	h.openUpdate(testRound, testReasons)
	h.must(StreamTurnStart{Claim: h.token})
	ended := h.locator()
	if err := h.m.HoldForPodReplacement(h.ctx, testRound, *h.claim().UpdateOpenedAt, ended.Incarnation, "replacement-1"); err != nil {
		t.Fatal(err)
	}
	if err := h.handle(StreamTurnEnd{Claim: h.token}); err != nil {
		t.Fatal(err)
	}
	refusal := checkRefusal()
	h.store.fail("PutClaim", refusal)
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(), Displaced: true}}
	if err := h.handle(gone); !errors.Is(err, refusal) {
		t.Fatalf("departure returned %v, want the refused claim write", err)
	}
	h.store.fail("PutClaim", nil)
	h.restart()
	c := h.claim()
	if !c.PodReplacement.Matches(c.Locator) || c.Locator.Incarnation != ended.Incarnation {
		t.Fatalf("the refused departure or the restart lost the hold of the process: %+v", c)
	}
	h.clock.setNow(h.clock.Now().Add(testProbe))
	h.rt.ScriptResume(fake.SpawnResult{Locator: podProcess(testOtherPod, 2)})
	h.must(gone)
	h.relaunched()
	if hold := h.store.load(h.token).PodReplacement; hold != (PodReplacementHold{}) {
		t.Fatalf("committed departure kept the old preparation: %+v", hold)
	}
}
