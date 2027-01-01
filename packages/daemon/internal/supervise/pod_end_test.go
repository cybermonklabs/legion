package supervise

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const evictedPodEnd = "Evicted: The node was low on resource: ephemeral-storage. Container roles was using 48Gi, which exceeds its request of 0."

func TestAnExhaustedClaimKeepsThePodEndThatRanItsBudgetOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})

	evicted := func() {
		t.Helper()
		h.must(RuntimeObservation{Observation: runtime.Observation{
			Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), PodEnd: evictedPodEnd,
		}})
	}
	limit := testLimits().LaunchFailures
	for death := 1; death < limit; death++ {
		evicted()
		h.relaunched()
		if stored := h.store.load(testToken); stored.PodEnd != "" || stored.Failure != "" {
			t.Fatalf("death %d: the relaunched claim holds pod end %q and failure %q, want both cleared",
				death, stored.PodEnd, stored.Failure)
		}
		h.must(StreamTurnStart{Claim: testToken})
		h.wantState(StateWorking)
	}

	evicted()

	h.wantState(StateExhausted)
	stored := h.store.load(testToken)
	if stored.State != StateExhausted || stored.Failure == "" {
		t.Fatalf("the stored claim is %s with failure %q, want it exhausted with the supervisor's sentence", stored.State, stored.Failure)
	}
	if stored.PodEnd != evictedPodEnd {
		t.Fatalf("the exhausted claim holds pod end %q, want %q: it is what the workflow names the cause from after a restart",
			stored.PodEnd, evictedPodEnd)
	}
}

func TestASecondReportOfOneDeathReplacesThePodEndTheFirstWrote(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, second string }{
		{"a second report that reads no pod end", ""},
		{"a second report that reads another pod end", "Evicted: The node was low on resource: memory."},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "the task"})
			h.must(StreamTurnStart{Claim: testToken})
			dead := h.locator()
			h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
			report := func(podEnd string) {
				t.Helper()
				gone := RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now(), PodEnd: podEnd}}
				if err := h.handle(gone); err == nil {
					t.Fatal("the relaunch the report raised was taken, want the lifecycle recheck's refusal of it")
				}
			}

			report(evictedPodEnd)
			if got := h.claim().PodEnd; got != evictedPodEnd {
				t.Fatalf("after the first report the claim holds pod end %q, want %q", got, evictedPodEnd)
			}
			report(row.second)
			got := h.claim()
			if got.Locator == nil || *got.Locator != dead {
				t.Fatalf("after the second report the claim records %+v, want the dead process %+v: no launch came between the two", got.Locator, dead)
			}
			if got.PodEnd != row.second {
				t.Errorf("after the second report the claim holds pod end %q, want the second report's %q", got.PodEnd, row.second)
			}
		})
	}
}

func TestAPodEndWithNULAndAQueryTokenIsHeldAsTheStoreKeepsIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	const want = "Evicted: The node was low\uFFFD on resource; see https://kubelet.example.test/why"

	gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		PodEnd: "Evicted: The node was low\x00 on resource; see https://kubelet.example.test/why?token=planted-query-token-5c1e"}}
	if err := h.handle(gone); err == nil {
		t.Fatal("the relaunch the report raised was taken, want the lifecycle recheck's refusal of it")
	}

	if got := h.claim().PodEnd; got != want {
		t.Errorf("the claim holds pod end %q, want %q, as the store keeps it", got, want)
	}
	if got := h.store.load(testToken).PodEnd; got != want {
		t.Errorf("the claim's write carries pod end %q, want %q", got, want)
	}
}
