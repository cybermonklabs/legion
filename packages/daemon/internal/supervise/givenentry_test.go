package supervise

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestTheGivenEntryIsWrittenWithTheDeliveryAndTheServedEntryAtItsRetirement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 0 {
		t.Fatalf("the claim was given entry %d and served entry %d, want entry 1 given and none served: the task is queued, not taken",
			c.GivenEntry, c.ServedEntry)
	}
	stored := h.store.load(testToken)
	if stored.GivenEntry != 1 || stored.Pending == nil || stored.Pending.Entry != 1 {
		t.Fatalf("the stored claim was given entry %d beside delivery %+v, want entry 1 beside the delivery carrying it",
			stored.GivenEntry, stored.Pending)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.take()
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
	err := h.handle(RequestDeliver{Claim: testToken, Task: "test it", ID: "outbox:41", Row: 41,
		Phase: phase.Testing, Generation: 7, Entry: 2})

	if !errors.Is(err, errBoom) {
		t.Fatalf("the deliver the store refused = %v, want the store's refusal", err)
	}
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
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})

	h.restart()

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("the restarted claim was given entry %d and served entry %d, want the 1 and 1 the store holds",
			c.GivenEntry, c.ServedEntry)
	}
}

// A task of an entry no take confirmed never reached the worker, so its retirement puts
func TestAnUnconfirmedRetirementMakesTheGivenEntryOwedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})

	h.must(RequestDeliver{Claim: testToken, Task: "test it", ID: "outbox:41", Row: 41,
		Phase: phase.Testing, Generation: 7, Entry: 2})
	if c := h.claim(); c.GivenEntry != 2 {
		t.Fatalf("the claim was given entry %d, want the queued 2", c.GivenEntry)
	}
	h.must(RequestSuspend{Claim: testToken, Reason: "the tree of LEGION-208 lingers", By: SuspendedByDaemon})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the suspension left %+v pending, want entry 2's task retired with the phase it was queued for", p)
	}
	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("after the retirement the claim was given entry %d and served entry %d, want both 1: a task no worker confirmed is owed again",
			c.GivenEntry, c.ServedEntry)
	}
	if stored := h.store.load(testToken); stored.GivenEntry != 1 {
		t.Fatalf("the stored claim was given entry %d, want the 1 the retirement put it back to", stored.GivenEntry)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "test it", ID: "outbox:42", Row: 42,
		Phase: phase.Testing, Generation: 7, Entry: 2})

	p := h.claim().Pending
	if p == nil || p.Entry != 2 || p.ID != "outbox:42" {
		t.Fatalf("the second start of entry 2 left %+v pending, want its task queued: the entry is owed again", p)
	}
	if c := h.claim(); c.GivenEntry != 2 {
		t.Fatalf("the claim was given entry %d after the second start, want 2", c.GivenEntry)
	}
}

func TestAnUnconfirmedRetirementBelowTheGivenEntryLowersNothing(t *testing.T) {
	t.Parallel()
	restored := fixture(StateReady)
	restored.GivenEntry, restored.ServedEntry = 3, 1
	restored.Pending.Phase, restored.Pending.Entry = phase.Implementing, 2
	restored.Pending.Generation = restored.Generation
	h := newHarnessOf(t, restored)
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}

	h.must(RequestSuspend{Claim: testToken, Reason: "the tree of LEGION-208 lingers", By: SuspendedByDaemon})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the suspension left %+v pending, want the phase's task retired", p)
	}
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
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})

	h.must(RequestDeliver{Claim: testToken, Task: "Continue. Reason: the pod came back.", ID: "outbox:41", Row: 41,
		Phase: phase.Implementing, Generation: 8})

	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("the queued resume left the claim given entry %d and served entry %d, want both 1: it carries no entry",
			c.GivenEntry, c.ServedEntry)
	}

	h.must(RequestSuspend{Claim: testToken, Reason: "the tree of LEGION-208 lingers", By: SuspendedByDaemon})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the suspension left %+v pending, want the resume's task retired with the phase it was queued for", p)
	}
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
	start := RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1}
	h.must(start)
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})
	prompts := len(h.prompts())

	h.must(start)

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the row run again queued %+v, want nothing: the claim was given entry 1 already", p)
	}
	if _, ok := h.store.delivery(testToken); ok {
		t.Error("the row run again wrote a delivery over the retired one")
	}
	h.wantPrompts(prompts)
	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 {
		t.Fatalf("after the row ran again the claim was given entry %d and served entry %d, want both 1",
			c.GivenEntry, c.ServedEntry)
	}
}

func TestASecondRowOfTheGivenEntryQueuesNothingWhileTheFirstIsLeased(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})
	first := h.pending()

	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:41", Row: 41,
		Phase: phase.Implementing, Generation: 7, Entry: 1})

	if p := h.pending(); p.ID != first.ID {
		t.Fatalf("the claim holds delivery %s, want the first row's %s: one entry reaches one claim once", p.ID, first.ID)
	}
	h.wantPrompts(1)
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
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", ID: "outbox:40", Row: 40,
		Phase: phase.Implementing, Generation: 7, Entry: 1})
	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})
	if c := h.claim(); c.GivenEntry != 1 || c.ServedEntry != 1 || c.Pending != nil {
		t.Fatalf("the claim was given entry %d, served entry %d and holds %+v, want 1, 1 and no task: the fixture's own premise",
			c.GivenEntry, c.ServedEntry, c.Pending)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "the architect's retry", ID: "outbox:41", Row: 41,
		Phase: phase.Implementing, Generation: 7, Entry: 1})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("a request of entry 1 carrying no resend queued %+v, want nothing: that entry's work was given once", p)
	}
	h.wantPrompts(1)

	retry := RequestDeliver{Claim: testToken, Task: "the architect's retry", ID: "outbox:42", Row: 42,
		Phase: phase.Implementing, Generation: 7, Entry: 1, ResendEntry: true}
	h.must(retry)

	p := h.pending()
	if p.ID != "outbox:42" || p.Task != "the architect's retry" || p.Entry != 1 {
		t.Fatalf("the resend queued %+v, want the retry's own task of entry 1: the claim takes it though it was given that entry", p)
	}
	h.wantPrompts(2)
	if rows := h.claim().DeliveredRows; !slices.Equal(rows, []int64{40, 42}) {
		t.Fatalf("the claim records rows %v, want 40 and 42: the resend is recorded by its row, which is what declines its retry", rows)
	}

	h.must(StreamTurnStart{Claim: testToken})
	h.take()
	h.must(StreamTurnEnd{Claim: testToken})
	prompts := len(h.prompts())

	h.must(retry)

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the resend's own row run again queued %+v, want nothing: the row-id guard still holds", p)
	}
	h.wantPrompts(prompts)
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
