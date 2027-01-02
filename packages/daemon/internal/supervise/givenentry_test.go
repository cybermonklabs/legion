package supervise

import "testing"

func TestEntryGivenRaisesTheGivenEntryAndNeverLowersIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	writes := len(h.store.history())

	if err := h.m.EntryGiven(h.ctx, "", 4); err != nil {
		t.Fatalf("record entry 4 as given: %v", err)
	}
	if c := h.claim(); c.GivenEntry != 4 {
		t.Fatalf("the claim was given entry %d, want the 4 recorded", c.GivenEntry)
	}
	if stored := h.store.load(testToken); stored.GivenEntry != 4 {
		t.Fatalf("the stored claim was given entry %d, want 4: the record is the claims row's", stored.GivenEntry)
	}
	written := len(h.store.history())
	if written != writes+1 {
		t.Fatalf("the claim was written %d times, want one write for the entry", written-writes)
	}

	for _, entry := range []int64{4, 3} {
		if err := h.m.EntryGiven(h.ctx, "", entry); err != nil {
			t.Fatalf("record entry %d as given: %v", entry, err)
		}
		if c := h.claim(); c.GivenEntry != 4 {
			t.Fatalf("after entry %d the claim was given entry %d, want the 4 it stood on: the number only rises",
				entry, c.GivenEntry)
		}
	}
	if got := len(h.store.history()); got != written {
		t.Fatalf("the claim was written %d more times for entries it already holds, want none", got-written)
	}
	h.restart()
	if c := h.claim(); c.GivenEntry != 4 {
		t.Fatalf("the restarted claim was given entry %d, want the 4 the store holds", c.GivenEntry)
	}
}
