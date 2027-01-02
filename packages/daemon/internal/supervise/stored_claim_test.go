package supervise

import (
	"reflect"
	"testing"
)

func TestStoredClaimClearsEveryFieldTheMachineOverlays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.m.mu.Lock()
	h.m.compacting = &compacting{}
	h.m.processGone = true
	reported, held := h.m.current(), copyClaim(h.m.claim)
	h.m.compacting, h.m.processGone = nil, false
	h.m.mu.Unlock()

	if !reported.Compacting || !reported.ProcessGone {
		t.Fatalf("the claim the machine reports carries %+v, want every overlay set", reported)
	}
	if stored, want := StoredClaim(reported), StoredClaim(held); !reflect.DeepEqual(stored, want) {
		t.Fatalf("the reported claim's stored form is\n%+v\nwant the held claim's\n%+v", stored, want)
	}
}
