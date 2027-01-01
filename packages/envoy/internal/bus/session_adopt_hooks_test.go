//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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

func TestAnAdoptingRestartJudgesTheCopiesByTheConsumerAnotherProcessMadeAgainUnderIt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	proxy := testnats.StartProxy(t, uri)
	owner, consumers, _ := namedConsumersThrough(t, uri, proxy.URL(), consumernames.ModeFixed)
	other, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect another process's session consumers: %v", err)
	}
	t.Cleanup(other.Close)
	const session, added = "ses_adopt_made_again", "notifications.team.added.message"
	ctx, filters := testwait.Context(t), []string{contracts.LegacyAgentSubject(session)}
	ensured, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	name := ensured.Name
	stored := []uint64{publishStored(t, owner, filters[0], "first")}
	pull := pullSessionNamed(t, consumers, session, name)
	if err := requireNext(t, pull, stored[0], "the first message").Ack(); err != nil {
		t.Fatalf("ack the first message: %v", err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, stored[0])
	before := waitForAckPending(t, consumers, session, 0)
	update := proxy.Withhold(consumerAPI("CREATE", name), `"action":"update"`)
	type restarted struct {
		start SessionConsumerStart
		err   error
	}
	var asked []PendingDeliveries
	ended := make(chan restarted, 1)
	go func() {
		start, err := consumers.RestartAtFloor(ctx, session, append(slices.Clone(filters), added), RestartAdopting(func(_ context.Context, pending PendingDeliveries) bool {
			asked = append(asked, pending)
			return true
		}))
		ended <- restarted{start, err}
	}()
	testwait.Receive(t, "the restart to send its update", update.Held())
	if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
		t.Fatalf("delete the consumer on another process's behalf: %v", err)
	}
	if _, err := other.upsert(ctx, name, before.Config, "create"); err != nil {
		t.Fatalf("make the consumer again on another process's behalf: %v", err)
	}
	stored = append(stored, publishStored(t, owner, filters[0], "second"), publishStored(t, owner, filters[0], "third"))
	open := pullSessionNamed(t, other, session, name)
	for i, seq := range stored {
		requireNext(t, open, seq, fmt.Sprintf("message %d, which the new consumer leaves unacknowledged", i+1))
	}
	open.Stop()
	made := waitForAckPending(t, other, session, len(stored))
	if made.Created.Equal(before.Created) || made.Delivered.Consumer == before.Delivered.Consumer {
		t.Fatalf("UNKNOWN: the new consumer, created %s with %d deliveries, is not told apart from the old one, created %s with %d", made.Created, made.Delivered.Consumer, before.Created, before.Delivered.Consumer)
	}
	update.Release()
	end := testwait.Receive(t, "the restart to end", ended)
	want := PendingDeliveries{FloorConsumer: made.AckFloor.Consumer, FloorStream: made.AckFloor.Stream, LastConsumer: made.Delivered.Consumer, LastStream: made.Delivered.Stream, Messages: uint64(made.NumAckPending)}
	if !slices.Equal(asked, []PendingDeliveries{want}) {
		t.Fatalf("the restart asked about the copies of %+v, want once about the new consumer's %+v: the consumer it read awaited no ack, and the one its update found awaits %d", asked, want, made.NumAckPending)
	}
	if end.err != nil || end.start.Created || !end.start.MadeAgain || !end.start.CreatedAt.Equal(made.Created) || end.start.HeldThrough != made.Delivered.Consumer || end.start.Requeued != 0 || end.start.ReadDelivered != made.Delivered.Consumer {
		t.Fatalf("restart = %+v, %v; want the new consumer, created %s, kept with its %d deliveries held and none put back", end.start, end.err, made.Created, made.Delivered.Consumer)
	}
}

func TestAnAdoptingRestartThatMakesItsConsumerAgainCountsTheDeliveriesItsRereadFound(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t, "ses_adopt_reread_handed")
	ctx := testwait.Context(t)
	stored := []uint64{publishStored(t, r.owner, r.filters[0], "first"), publishStored(t, r.owner, r.filters[0], "second")}
	lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
	for i, seq := range stored {
		requireNext(t, lost, seq, fmt.Sprintf("message %d the lost relay takes", i+1))
	}
	if info := waitForAckPending(t, r.adopter, r.session, 2); info.NumWaiting == 0 {
		t.Fatal("the lost relay leaves no request waiting, want one: its second asks for two messages")
	}
	var trailed int
	r.adopter.SetRestartRead(func(info *jetstream.ConsumerInfo) {
		trailed++
		info.Delivered = info.AckFloor
	})
	start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(func(context.Context, PendingDeliveries) bool { return false }))
	if err != nil || trailed != 1 || !start.Created {
		t.Fatalf("the restart whose first read (%d such) reports no delivery above the ack floor = %+v, %v; want the consumer made again for the request that waits, as no copy is held", trailed, start, err)
	}
	if start.PriorSent != 2 || start.PriorDelivered != stored[1] || start.HandedOut < stored[1] {
		t.Fatalf("the consumer made again counts the old one's %d deliveries up to %d, %d handed out; want the reread's 2 up to %d, both handed out, not the first read's none", start.PriorSent, start.PriorDelivered, start.HandedOut, stored[1])
	}
}
