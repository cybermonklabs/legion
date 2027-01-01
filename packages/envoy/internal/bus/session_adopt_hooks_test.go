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

func TestAnAdoptedPullCountsOnlyTheMessagesPutBackThoughItKeptEarlierCopies(t *testing.T) {
	t.Parallel()
	refused := errors.New("injected: the consumer's info is refused")
	for _, row := range []struct {
		name      string
		session   string
		reread    error
		confirmed bool
	}{
		{name: "the adoption reads the consumer and drops the earlier copy", session: "ses_put_back_read"},
		{name: "the adoption cannot read the consumer and keeps the earlier copy of the message given back", session: "ses_put_back_unread", reread: refused},
		{name: "the adoption reads the consumer and drops the copy of a message the lost relay confirmed", session: "ses_confirmed_read", confirmed: true},
		{name: "the adoption cannot read the consumer and keeps the copy of a message the lost relay confirmed", session: "ses_confirmed_unread", reread: refused, confirmed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newAdoptRig(t, row.session)
			ctx := testwait.Context(t)
			first := publishStored(t, r.owner, r.filters[0], "first")
			private := pullSessionNamed(t, r.lost, r.session, r.name)
			requireNext(t, private, first, "the message a relay on an inbox of its own takes")
			private.Stop()
			pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
			read := uint64(2)
			if row.confirmed {
				confirmed := publishStored(t, r.owner, r.filters[0], "confirmed")
				taker := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
				requireNext(t, taker, confirmed, "the message the lost relay takes and confirms after the adopting pull subscribed")
				if err := r.owner.Connection().Publish(r.awaitCopy(t, confirmed, 1).Reply, []byte("+ACK")); err != nil {
					t.Fatalf("confirm the message as the lost relay's pull would: %v", err)
				}
				waitForAckPending(t, r.adopter, r.session, 1)
				read++
			}
			second := publishStored(t, r.owner, r.filters[0], "second")
			lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
			requireNext(t, lost, second, "the message the lost relay takes after the adopting pull subscribed")
			given := r.awaitCopy(t, second, 1)
			if err := r.owner.Connection().Publish(given.Reply, []byte("-NAK")); err != nil {
				t.Fatalf("give the second message back as the lost relay's pull would: %v", err)
			}
			if err := r.owner.Connection().Flush(); err != nil {
				t.Fatalf("flush the give-back: %v", err)
			}
			if info := waitForAckPending(t, r.adopter, r.session, 2); info.NumWaiting != 0 {
				t.Fatalf("%d requests wait, want none: each relay's request asked for one message", info.NumWaiting)
			}
			r.adopter.SetRequeueFault(func() bool { return true })
			start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(func(context.Context, PendingDeliveries) bool { return false }))
			r.adopter.SetRequeueFault(nil)
			if err != nil || start.Created || start.Requeued != 2 || start.ReadDelivered != read {
				t.Fatalf("restart = %+v, %v; want the consumer kept, its two unacknowledged messages to come back, its %d deliveries read", start, err, read)
			}
			if row.reread != nil {
				r.adopter.SetInfoFault(func(string) error { return row.reread })
			}
			err = pull.Adopt(ctx, start, nil)
			r.adopter.SetInfoFault(nil)
			if err != nil {
				t.Fatalf("adopt: %v", err)
			}
			came, err := pull.AwaitRequeued(ctx, start)
			if err != nil || came != 1 {
				t.Fatalf("AwaitRequeued = %d, %v; want 1: only the message given back came back, whatever earlier copies the pull holds, and the first waits out the stopped relay's ack wait of %v", came, err, SessionConsumerAckWait)
			}
			if missing, err := r.adopter.NotReturned(ctx, start, came); err != nil || missing != 1 {
				t.Fatalf("NotReturned = %d, %v; want 1, the first message, so the relay restarts again", missing, err)
			}
		})
	}
}
