package supervise

import "testing"

func TestAnEventWithNULAndAnInvalidByteReachesTheClaimAsTheStoreKeepsIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	const want = PodRoundPrefix + "9d3f0c7a-\uFFFD-2b41-\uFFFD-4a39"

	h.must(PodUpdateOpen{Claim: h.token, Round: PodRound("9d3f0c7a-\x00-2b41-\xff-4a39"), Reasons: testReasons})

	if got := h.claim().UpdateRound; got != want {
		t.Fatalf("the claim records the round %q, want %q, the round as the store keeps it", got, want)
	}
	if stored := h.store.load(h.token).UpdateRound; stored != want {
		t.Fatalf("the store was handed the round %q, want %q", stored, want)
	}
	h.must(PodUpdateSignalled{Claim: h.token, Generation: h.generation(), Session: session, Round: want, Head: "c0ffee"})
	if h.claim().UpdateSignalledAt == nil {
		t.Fatalf("the worker's answer naming the round %q, as the claim records it, did not count", want)
	}
}
