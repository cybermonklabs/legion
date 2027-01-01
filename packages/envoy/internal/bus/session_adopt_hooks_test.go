//go:build testhooks

package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAdoptedPullHandsOnTheFirstDeliveryOfAConsumerMadeAgainBeforeTheAdoption(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		session string
		reread  error
	}{
		{name: "the adoption reads the new consumer", session: "ses_made_again_before_adoption"},
		{name: "the adoption cannot read the consumer", session: "ses_made_again_unread", reread: errors.New("injected: the consumer's info is refused")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newAdoptRig(t, row.session)
			ctx := testwait.Context(t)
			first := publishStored(t, r.owner, r.filters[0], "first")
			lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
			if err := requireNext(t, lost, first, "the message the lost relay takes").Ack(); err != nil {
				t.Fatalf("ack the first message: %v", err)
			}
			waitForAckPending(t, r.adopter, r.session, 0)
			pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
			start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(r.heldCopies))
			if err != nil || start.Created || start.ReadDelivered != 1 {
				t.Fatalf("restart = %+v, %v; want the consumer kept, its one delivery read", start, err)
			}
			if _, err := r.lost.delete(ctx, r.name); err != nil {
				t.Fatalf("delete the consumer as another listener does: %v", err)
			}
			second := publishStored(t, r.owner, r.filters[0], "second")
			if _, err := r.lost.Ensure(ctx, r.session, r.filters, second); err != nil {
				t.Fatalf("make the consumer again at the message after the first: %v", err)
			}
			peer := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
			if msg := requireNext(t, peer, second, "the new consumer's first delivery, to another relay's request"); msg.ConsumerSeq != 1 {
				t.Fatalf("UNKNOWN: the new consumer delivered the second message at consumer sequence %d, want 1, a sequence the restart read", msg.ConsumerSeq)
			}
			r.awaitCopy(t, second, 1)
			if row.reread != nil {
				r.adopter.SetInfoFault(func(string) error { return row.reread })
			}
			err = pull.Adopt(ctx, start, nil)
			r.adopter.SetInfoFault(nil)
			if err != nil {
				t.Fatalf("adopt: %v", err)
			}
			within, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			if msg, err := pull.Next(within); err != nil || msg.StreamSeq != second {
				t.Fatalf("within R2's 15 s the adopted pull handed on %d (%v), want the message stored at %d: the consumer made again after the restart's read delivered it at a consumer sequence that read saw, and its ack wait holds it %v", msg.StreamSeq, err, second, SessionConsumerAckWait)
			}
		})
	}
}
