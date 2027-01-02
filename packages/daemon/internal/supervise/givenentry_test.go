package supervise

import (
	"slices"
	"testing"
)

func TestTheGivenEntryIsWrittenWithTheDeliveryAndTheServedEntryAtItsRetirement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 0 {
		t.Fatalf("the claim was given entry %d and served entry %d, want entry 1 given and none served: the task is queued, not taken",
			c.GivenEntry, c.ServedEntry)
	}
	stored := h.store.load(testToken)
	if stored.GivenEntry != 1 {
		t.Fatalf("the stored claim was given entry %d beside delivery, want entry 1 beside the delivery carrying it",
			stored.GivenEntry)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("after the turn the claim was given entry %d and served entry %d, want 1 and 1",
			c.GivenEntry, c.ServedEntry)
	}
	if stored := h.store.load(testToken); stored.GivenEntry != 1 || stored.ServedEntry != 1 {
		t.Fatalf("after the turn the stored claim was given entry %d and served entry %d, want 1 and 1",
			stored.GivenEntry, stored.ServedEntry)
	}

	h.store.fail("PutDelivery", errBoom)

	if c := h.claim(); c.GivenEntry != 1 {
		t.Fatalf("the claim was given entry %d after the write was refused, want the 1 the store holds: the entry is written with the delivery",
			c.GivenEntry)
	}
	if stored := h.store.load(testToken); stored.GivenEntry != 1 {
		t.Fatalf("the stored claim was given entry %d after the write was refused, want 1", stored.GivenEntry)
	}
}

func TestARestartReadsTheGivenEntryAndTheServedEntryBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	h.restart()

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("the restarted claim was given entry %d and served entry %d, want the 1 and 1 the store holds",
			c.GivenEntry, c.ServedEntry)
	}
}

func TestAnUnconfirmedRetirementMakesTheGivenEntryOwedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if c := h.claim(); c.GivenEntry != 2 {
		t.Fatalf("the claim was given entry %d, want the queued 2", c.GivenEntry)
	}
	h.must(RequestEnd{Claim: testToken, Reason: "the tree of LEGION-208 lingers"})

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("after the retirement the claim was given entry %d and served entry %d, want both 1: a task no worker confirmed is owed again",
			c.GivenEntry, c.ServedEntry)
	}
	if stored := h.store.load(testToken); stored.GivenEntry != 1 {
		t.Fatalf("the stored claim was given entry %d, want the 1 the retirement put it back to", stored.GivenEntry)
	}

	if c := h.claim(); c.GivenEntry != 2 {
		t.Fatalf("the claim was given entry %d after the second start, want 2", c.GivenEntry)
	}
}

func TestAnUnconfirmedRetirementBelowTheGivenEntryLowersNothing(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.GivenEntry, restored.ServedEntry = 3, 1
	h := newHarnessOf(t, restored)

	h.must(RequestEnd{Claim: testToken, Reason: "the tree of LEGION-208 lingers"})

	if c := h.claim(); c.GivenEntry != 3 || c.ServedEntry != 1 {
		t.Fatalf("after the retirement of entry 2's task the claim was given entry %d and served entry %d, want 3 and 1: the retirement of an older task lowers nothing",
			c.GivenEntry, c.ServedEntry)
	}
	if stored := h.store.load(testToken); stored.GivenEntry != 3 {
		t.Fatalf("the stored claim was given entry %d, want the 3 it stood on", stored.GivenEntry)
	}
}

func TestADeliveryOfNoEntryLeavesTheGivenEntryAndTheServedEntryAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("the queued resume left the claim given entry %d and served entry %d, want both 1: it carries no entry",
			c.GivenEntry, c.ServedEntry)
	}

	h.must(RequestEnd{Claim: testToken, Reason: "the tree of LEGION-208 lingers"})

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("the retired resume left the claim given entry %d and served entry %d, want both 1: a delivery of no entry moves neither",
			c.GivenEntry, c.ServedEntry)
	}
	if stored := h.store.load(testToken); stored.GivenEntry != 1 || stored.ServedEntry != 1 {
		t.Fatalf("the stored claim was given entry %d and served entry %d, want both 1", stored.GivenEntry, stored.ServedEntry)
	}
}

func TestARowRunAgainAfterTheGivenEntryWasRetiredQueuesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("after the row ran again the claim was given entry %d and served entry %d, want both 1",
			c.GivenEntry, c.ServedEntry)
	}
}

func TestASecondRowOfTheGivenEntryQueuesNothingWhileTheFirstIsLeased(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	if rows := h.claim().DeliveredRows; !slices.Equal(rows, []int64{40}) {
		t.Fatalf("the claim records rows %v, want only the 40 it queued a task from", rows)
	}
	if c := h.claim(); c.GivenEntry != 1 {
		t.Fatalf("the claim was given entry %d, want 1", c.GivenEntry)
	}
}

func TestAResendOfTheGivenEntryQueuesItsTaskWhereTheEntryAloneDeclinesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("the claim was given entry %d, served entry %d and holds, want 1, 1 and no task: the fixture's own premise",
			c.GivenEntry, c.ServedEntry)
	}

	if rows := h.claim().DeliveredRows; !slices.Equal(rows, []int64{40, 42}) {
		t.Fatalf("the claim records rows %v, want 40 and 42: the resend is recorded by its row, which is what declines its retry", rows)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

}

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
}
