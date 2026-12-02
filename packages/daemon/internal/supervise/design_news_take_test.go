package supervise

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A report of the take's turn that carries a provider error never makes the take's credit of news
// of the approved design final: the ladder takes the task back (takeToLadder, clearTake), and that
// take-back ends the credit — the copy goes from the delivery, and its write ends what the store
// read as taken — so the take after the ladder's wait renders the news again and its accept
// credits it again. Only the finish of a take's turn, the report naming its number with no provider
// error, marks the credit final (Delivery.Ran, finishTask), in the one write before the retirement.
// A Ran written at the provider error's report would fold into the told rows news whose turn
// failed, and the retake's news would be owed by nothing.
func TestAProviderErrorEndsTheCreditOfATakeCarryingNewsAndItsRetakeCarriesItAgain(t *testing.T) {
	answer := &designNewsAnswer{task: queuedTask, news: []byte(queuedNews)}
	recorded := &takeCreditStore{}
	h := newTakeHarnessOf(t, queuedClaim(), func(d *Deps) {
		d.DesignNews = answer.answer
		recorded.Store, d.Store = d.Store, recorded
	})
	h.reach(StateReady)
	h.must(newsStart("outbox:50", 50))
	first := h.wantPrompts(1)[0]
	wantCredited(t, h, "after the first take", []byte(queuedNews))
	h.must(StreamTurnStart{Claim: testToken})

	h.errorTurn(ProviderError{Message: "overloaded_error", Status: 529})

	stored, ok := h.store.delivery(testToken)
	if !ok || !stored.ConfirmedAt.IsZero() || len(stored.Carried) != 0 || stored.Ran {
		t.Fatalf("stored delivery after the provider error = %+v (held %t), want the take and its credit taken back, nothing final", stored, ok)
	}

	h.advance(30 * time.Second)
	retake := h.wantPrompts(2)[1]
	if retake.DeliveryID != first.DeliveryID || !strings.HasSuffix(retake.Message, queuedTask) {
		t.Fatalf("the take after the ladder's wait = %+v, want %s answered the news again, ending %q", retake, first.DeliveryID, queuedTask)
	}
	// Asked at the first take, at the ladder's end, which decides the take before it writes the
	// value again (offerPending, takeable), and at the retake.
	if len(answer.asked) != 3 {
		t.Fatalf("DesignNews was asked %d times, want three times: the retake renders the news again", len(answer.asked))
	}
	wantCredited(t, h, "after the retake", []byte(queuedNews))

	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("pending after the clean report = %+v, want the task finished", p)
	}
	recorded.mu.Lock()
	var finals []int
	writes := len(recorded.writes)
	for i, written := range recorded.writes {
		if written.ID == first.DeliveryID && written.Ran {
			finals = append(finals, i)
		}
	}
	recorded.mu.Unlock()
	if len(finals) != 1 || finals[0] != writes-1 {
		t.Fatalf("the writes marking %s's credit final are at %v of %d writes, want the one, the last before its retirement", first.DeliveryID, finals, writes)
	}
}

type takeCreditStore struct {
	Store
	mu     sync.Mutex
	writes []Delivery
}

func (s *takeCreditStore) PutDelivery(ctx context.Context, token claim.Token, d Delivery) error {
	return s.record(d, s.Store.PutDelivery(ctx, token, d))
}

func (s *takeCreditStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error {
	return s.record(d, s.Store.PutClaimAndDelivery(ctx, c, d))
}

func (s *takeCreditStore) record(d Delivery, err error) error {
	if err == nil {
		s.mu.Lock()
		s.writes = append(s.writes, d)
		s.mu.Unlock()
	}
	return err
}
