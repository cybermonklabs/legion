package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type adoptRig struct {
	owner   *Client
	adopter *SessionConsumers
	lost    *SessionConsumers
	session string
	name    string
	filters []string
	inbox   string
	copies  chan *nats.Msg
	held    map[uint64]*nats.Msg
}

func newAdoptRig(t *testing.T, session string) *adoptRig {
	t.Helper()
	return newAdoptRigAcking(t, session, 0)
}

func newAdoptRigAcking(t *testing.T, session string, ackWait time.Duration) *adoptRig {
	t.Helper()
	uri := testnats.URL(t)
	owner, adopter := sessionConsumersThrough(t, uri, uri)
	if ackWait > 0 {
		adopter.SetAckWait(ackWait)
	}
	lost, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect the lost relay's session consumers: %v", err)
	}
	t.Cleanup(lost.Close)
	r := &adoptRig{owner: owner, adopter: adopter, lost: lost, session: session,
		filters: []string{contracts.LegacyAgentSubject(session)}, copies: make(chan *nats.Msg, 64), held: map[uint64]*nats.Msg{}}
	created, err := adopter.Ensure(testwait.Context(t), session, r.filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	r.name = created.Name
	r.inbox = adopter.NewInbox() + "." + created.Name
	if _, err := adopter.SubscribeCopies(r.inbox+".*", func(msg *nats.Msg) { r.copies <- msg }); err != nil {
		t.Fatalf("subscribe the copies: %v", err)
	}
	return r
}

func (r *adoptRig) take(msg *nats.Msg) *nats.MsgMetadata {
	meta, err := msg.Metadata()
	if err != nil {
		return nil
	}
	if msg.Reply != "" {
		r.held[meta.Sequence.Consumer] = msg
	}
	return meta
}

func (r *adoptRig) heldCopies(ctx context.Context, pending PendingDeliveries) bool {
	from, through := pending.FloorConsumer, pending.LastConsumer
	waited := time.After(time.Second)
	for {
		complete, streams := true, map[uint64]bool{}
		for seq := from + 1; seq <= through; seq++ {
			if msg := r.held[seq]; msg == nil {
				complete = false
			} else if meta, err := msg.Metadata(); err == nil {
				streams[meta.Sequence.Stream] = true
			}
		}
		if complete {
			return uint64(len(streams)) == pending.Messages
		}
		select {
		case msg := <-r.copies:
			r.take(msg)
		case <-waited:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (r *adoptRig) copiesOf(from, through uint64) []*nats.Msg {
	var copies []*nats.Msg
	for seq := from + 1; seq <= through; seq++ {
		copies = append(copies, r.held[seq])
	}
	return copies
}

func (r *adoptRig) awaitCopy(t *testing.T, seq, delivered uint64) *nats.Msg {
	t.Helper()
	for {
		msg := testwait.Receive(t, fmt.Sprintf("a copy of the message stored at %d, delivered %d times", seq, delivered), r.copies)
		if meta := r.take(msg); meta != nil && meta.Sequence.Stream == seq && meta.NumDelivered == delivered {
			return msg
		}
	}
}

func TestARestartAdoptingTheRequestsOnItsInboxKeepsTheConsumer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		taken        int
		adopting     bool
		held         bool
		wantCreated  bool
		wantHeld     uint64
		wantRequeued int
	}{
		{name: "copies held, a request waits", taken: 2, adopting: true, held: true, wantHeld: 2},
		{name: "copies held, no request waits", taken: 1, adopting: true, held: true, wantHeld: 1},
		{name: "a copy missing, a request waits", taken: 2, adopting: true, wantCreated: true},
		{name: "a copy missing, no request waits", taken: 1, adopting: true, wantRequeued: 1},
		{name: "control: no adoption, a request waits", taken: 2, wantCreated: true},
		{name: "control: no adoption, no request waits", taken: 1, wantRequeued: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newAdoptRig(t, "ses_adopt")
			ctx := testwait.Context(t)
			stored := []uint64{publishStored(t, r.owner, r.filters[0], "first"), publishStored(t, r.owner, r.filters[0], "second")}
			lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
			for i, seq := range stored[:row.taken] {
				requireNext(t, lost, seq, fmt.Sprintf("message %d the lost relay takes", i+1))
			}
			waiting := row.taken == 2
			if info := waitForAckPending(t, r.adopter, r.session, row.taken); (info.NumWaiting > 0) != waiting {
				t.Fatalf("the lost relay leaves %d requests waiting, want waiting %v: its first asks for one message, its second for two", info.NumWaiting, waiting)
			}
			var options []RestartOption
			if row.adopting {
				options = append(options, RestartAdopting(func(ctx context.Context, pending PendingDeliveries) bool {
					return row.held && r.heldCopies(ctx, pending)
				}))
			}
			pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
			start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, options...)
			if err != nil {
				t.Fatalf("restart: %v", err)
			}
			wantAdopted := row.adopting && !row.wantCreated && row.wantRequeued == 0
			if start.Created != row.wantCreated || start.HeldThrough != row.wantHeld || start.Requeued != row.wantRequeued || start.AdoptedRequests != wantAdopted {
				t.Fatalf("restart = created %v, held through %d, requeued %d, adopted requests %v; want created %v, held through %d, requeued %d, adopted requests %v",
					start.Created, start.HeldThrough, start.Requeued, start.AdoptedRequests, row.wantCreated, row.wantHeld, row.wantRequeued, wantAdopted)
			}
			if row.wantCreated {
				return
			}
			after := consumerInfo(t, r.adopter, r.session)
			if (after.NumWaiting > 0) != waiting {
				t.Fatalf("after the restart %d requests wait, want waiting %v", after.NumWaiting, waiting)
			}
			if row.wantHeld > 0 {
				if after.NumAckPending != row.taken || after.NumRedelivered != 0 {
					t.Fatalf("after the restart %d messages await an ack, %d of them delivered again; want the %d taken, none put back", after.NumAckPending, after.NumRedelivered, row.taken)
				}
			}
			if err := pull.Adopt(ctx, start, r.copiesOf(0, start.HeldThrough)); err != nil {
				t.Fatalf("begin: %v", err)
			}
			for i, seq := range stored {
				requireNext(t, pull, seq, fmt.Sprintf("message %d of those stored before the restart", i+1))
			}
		})
	}
}

func TestAnAdoptingRestartKeepsItsConsumerWhileNATSNamesAnOldEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		held   bool
		oldEnd bool
	}{
		{name: "every message acknowledged", oldEnd: true},
		{name: "two deliveries held", held: true, oldEnd: true},
		{name: "control: two deliveries held, NATS names the true end", held: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOldEndRig(t, consumernames.ModeFixed, 5)
			ctx := testwait.Context(t)
			a := &adoptRig{owner: r.owner, adopter: r.consumers, session: r.session, name: r.made.Name, filters: r.filters,
				inbox: r.consumers.NewInbox() + "." + r.made.Name, copies: make(chan *nats.Msg, 64), held: map[uint64]*nats.Msg{}}
			if _, err := a.adopter.SubscribeCopies(a.inbox+".*", func(msg *nats.Msg) { a.copies <- msg }); err != nil {
				t.Fatalf("subscribe the copies: %v", err)
			}
			floor, held := r.made.AckFloor.Consumer, uint64(0)
			var taken []uint64
			if row.held {
				lost := pullSessionNamed(t, r.another(t).consumers, r.session, r.made.Name, PullInbox(a.inbox))
				for _, body := range []string{"six", "seven"} {
					seq := publishStored(t, r.owner, r.filters[0], body)
					requireNext(t, lost, seq, "a message the lost relay takes and never acknowledges")
					taken = append(taken, seq)
				}
				waitForAckPending(t, r.consumers, r.session, len(taken))
				for _, seq := range taken {
					a.awaitCopy(t, seq, 1)
				}
				held = floor + uint64(len(taken))
			}
			if row.oldEnd {
				r.copies.NameEnd(r.stored[1], 0)
			}
			pull := pullSessionNamed(t, a.adopter, r.session, r.made.Name, PullInbox(a.inbox), PullDeferred())
			start, err := a.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(a.heldCopies))
			if err != nil {
				t.Fatalf("restart: %v", err)
			}
			r.requireKept(t, start, row.oldEnd)
			if start.HeldThrough != held || start.Requeued != 0 || !start.AdoptedRequests {
				t.Fatalf("restart = held through %d, requeued %d, adopted requests %v; want held through %d, none put back, the requests adopted",
					start.HeldThrough, start.Requeued, start.AdoptedRequests, held)
			}
			if err := pull.Adopt(ctx, start, a.copiesOf(floor, start.HeldThrough)); err != nil {
				t.Fatalf("adopt: %v", err)
			}
			for _, seq := range taken {
				requireNext(t, pull, seq, "the copy of a delivery the restart held")
			}
			requireNext(t, pull, publishStored(t, r.owner, r.filters[0], "stored after the restart"),
				"the adopted pull delivers what the stream stores meanwhile")
			r.settle(t, start, false, row.oldEnd, "the restart judged the end before it adopted the requests")
		})
	}
}

func TestARestartCountsTheMessageTheLostRelayTookAsHandedOutBefore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		adopting bool
	}{
		{name: "adopted: the held copy", adopting: true},
		{name: "control: put back"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newAdoptRig(t, "ses_handed_out")
			ctx := testwait.Context(t)
			taken := publishStored(t, r.owner, r.filters[0], "taken")
			lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
			requireNext(t, lost, taken, "the message the lost relay takes and never acknowledges")
			waitForAckPending(t, r.adopter, r.session, 1)
			var options []RestartOption
			if row.adopting {
				r.awaitCopy(t, taken, 1)
				options = append(options, RestartAdopting(r.heldCopies))
			}
			pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
			start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, options...)
			if err != nil || start.Created || (start.HeldThrough != 0) != row.adopting {
				t.Fatalf("restart = %+v, %v; want the consumer kept, the delivery held %v", start, err, row.adopting)
			}
			if err := pull.Adopt(ctx, start, r.copiesOf(0, start.HeldThrough)); err != nil {
				t.Fatalf("adopt: %v", err)
			}
			again := requireNext(t, pull, taken, "the message the lost relay took")
			if !start.HandedOutBefore(again) {
				t.Errorf("the message the lost relay took came delivered %d times, with HandedOut %d, and counts as never handed out", again.Delivered, start.HandedOut)
			}
			later := requireNext(t, pull, publishStored(t, r.owner, r.filters[0], "stored after the restart"), "the message stored after the restart")
			if start.HandedOutBefore(later) {
				t.Errorf("control: the message stored after the restart came delivered %d times, with HandedOut %d, and counts as handed out before", later.Delivered, start.HandedOut)
			}
		})
	}
}

func TestASeededPullHandsOnEachDeliveryTheRestartReadOnceAndEachLaterOne(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t, "ses_seeded")
	ctx := testwait.Context(t)
	first := publishStored(t, r.owner, r.filters[0], "first")
	second := publishStored(t, r.owner, r.filters[0], "second")
	lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
	requireNext(t, lost, first, "the first message the lost relay takes")
	pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
	requireNext(t, lost, second, "the message the lost relay takes after the adopting pull subscribed")
	waitForAckPending(t, r.adopter, r.session, 2)
	start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(r.heldCopies))
	if err != nil || start.HeldThrough != 2 {
		t.Fatalf("restart = %+v, %v; want the two deliveries held", start, err)
	}
	if err := pull.Adopt(ctx, start, r.copiesOf(0, 2)); err != nil {
		t.Fatalf("begin: %v", err)
	}
	requireNext(t, pull, first, "the copy the pull was seeded with")
	given := requireNext(t, pull, second, "the delivery the pull held and was seeded with a copy of, once")

	if err := r.owner.Connection().Publish(r.held[1].Reply, []byte("-NAK")); err != nil {
		t.Fatalf("return the first message as the lost relay's pull would: %v", err)
	}
	r.awaitCopy(t, first, 2)
	later := publishStored(t, r.owner, r.filters[0], "later")
	if again := requireNext(t, pull, first, "the returned first message, which the server delivered after the restart's read"); again.Delivered < 2 {
		t.Fatalf("the returned message came delivered %d times, want its delivery after the return", again.Delivered)
	}
	requireNext(t, pull, later, "the message stored after the restart")

	if err := given.NakWithDelay(0); err != nil {
		t.Fatalf("give the second message back: %v", err)
	}
	if again := requireNext(t, pull, second, "the message the relay gave back"); again.Delivered < 2 {
		t.Fatalf("the message given back came delivered %d times, want its delivery after the give-back", again.Delivered)
	}
	quiet, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if msg, err := pull.Next(quiet); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the pull then handed on the message stored at %d (%v), want nothing more", msg.StreamSeq, err)
	}
}

func TestAnAdoptingPullRenewsOnlyOnItsOwnRequestsExpiry(t *testing.T) {
	t.Parallel()
	t.Run("the lost relay's request expires", func(t *testing.T) {
		t.Parallel()
		r := newAdoptRig(t, "ses_own_expiry")
		r.lost.pullExpires, r.lost.pullHeartbeat = time.Second, 400*time.Millisecond
		pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
		pull := adoptedPull(t, r)
		handOnEach(t, pull)
		for {
			msg := testwait.Receive(t, "the expiry of the lost relay's request", r.copies)
			if status, _ := pullStatus(msg); status == pullStatusExpired {
				break
			}
		}
		settled := time.Now().Add(time.Second)
		for time.Now().Before(settled) {
			if info := consumerInfo(t, r.adopter, r.session); info.NumWaiting != 1 {
				t.Fatalf("once the lost relay's request ended %d requests wait, want the adopting pull's one: it renews only once its own request ends", info.NumWaiting)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	t.Run("the lost relay's request takes messages, which the pull hands on", func(t *testing.T) {
		t.Parallel()
		r := newAdoptRig(t, "ses_own_inherited")
		const lostExpires = 8 * time.Second
		r.lost.pullExpires, r.lost.pullHeartbeat = lostExpires, time.Second
		r.adopter.pullExpires, r.adopter.pullHeartbeat = 5*time.Second, time.Second
		pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox), PullRequeued(3))
		handed := handOnEach(t, adoptedPull(t, r))
		most := 0
		for index := range 5 {
			seq := publishStored(t, r.owner, r.filters[0], fmt.Sprintf("message %d", index))
			select {
			case msg := <-handed:
				if msg.StreamSeq != seq {
					t.Fatalf("the pull handed on the message stored at %d, want the one stored at %d", msg.StreamSeq, seq)
				}
			case <-time.After(15 * time.Second):
				t.Fatalf("the pull handed on nothing within R2's 15 s of the message stored at %d", seq)
			}
			for settled := time.Now().Add(300 * time.Millisecond); time.Now().Before(settled); time.Sleep(20 * time.Millisecond) {
				most = max(most, consumerInfo(t, r.adopter, r.session).NumWaiting)
			}
		}
		if most > 2 {
			t.Fatalf("while the lost relay's request took messages up to %d requests waited, want 2 at most: that request and the pull's own one, which it renews only once its own request ends", most)
		}
		if !testwait.Holds(lostExpires+3*time.Second, 50*time.Millisecond, func() bool { return consumerInfo(t, r.adopter, r.session).NumWaiting == 1 }) {
			t.Fatalf("%v after the last message %d requests wait, want the lost relay's ended and the pull's own one", lostExpires+3*time.Second, consumerInfo(t, r.adopter, r.session).NumWaiting)
		}
		for settled := time.Now().Add(time.Second); time.Now().Before(settled); time.Sleep(50 * time.Millisecond) {
			if waiting := consumerInfo(t, r.adopter, r.session).NumWaiting; waiting != 1 {
				t.Fatalf("once the lost relay's request ended %d requests wait, want the pull's own one", waiting)
			}
		}
		select {
		case msg := <-handed:
			t.Fatalf("the pull handed on the message stored at %d again, delivered %d times; want each message once", msg.StreamSeq, msg.Delivered)
		default:
		}
	})
}

func adoptedPull(t *testing.T, r *adoptRig) *SessionPull {
	t.Helper()
	ctx := testwait.Context(t)
	pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
	start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(r.heldCopies))
	if err != nil || start.Created {
		t.Fatalf("restart = %+v, %v; want the consumer kept with the lost relay's request", start, err)
	}
	if err := pull.Adopt(ctx, start, nil); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if info := waitForWaiting(t, r.adopter, r.session, 2); info.NumWaiting != 2 {
		t.Fatalf("%d requests wait, want the lost relay's and the adopting pull's", info.NumWaiting)
	}
	return pull
}

func handOnEach(t *testing.T, pull *SessionPull) <-chan SessionMessage {
	t.Helper()
	nextCtx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	handed := make(chan SessionMessage, 16)
	go func() {
		defer close(ended)
		for {
			msg, err := pull.Next(nextCtx)
			if err != nil {
				return
			}
			_ = msg.Ack()
			handed <- msg
		}
	}()
	t.Cleanup(func() {
		stop()
		<-ended
	})
	return handed
}

func TestAnAdoptingPullHandsOnARequeuedMessageItHeldOnce(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t, "ses_held_requeued")
	ctx := testwait.Context(t)
	first := publishStored(t, r.owner, r.filters[0], "first")
	pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
	lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
	requireNext(t, lost, first, "the message the lost relay takes after the adopting pull subscribed")
	r.awaitCopy(t, first, 1)
	if info := waitForAckPending(t, r.adopter, r.session, 1); info.NumWaiting != 0 {
		t.Fatalf("%d requests wait, want none: the lost relay's asked for one message", info.NumWaiting)
	}
	start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(func(context.Context, PendingDeliveries) bool { return false }))
	if err != nil || start.Created || start.Requeued != 1 || start.ReadDelivered != 1 {
		t.Fatalf("restart = %+v, %v; want the consumer kept, its one message put back, its one delivery read", start, err)
	}
	if err := pull.Adopt(ctx, start, nil); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	requireNext(t, pull, first, "the message the restart put back")
	later := publishStored(t, r.owner, r.filters[0], "later")
	requireNext(t, pull, later, "the message stored after the restart, not the first one again")
}

func TestAnAdoptedPullHandsOnTheDeliveriesOfItsConsumerMadeAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		received bool
	}{
		{name: "after its own request took a message, the new consumer delivers to another relay's request", received: true},
		{name: "before it received anything, the new consumer delivers to its own request"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newAdoptRig(t, "ses_adopted_made_again")
			ctx := testwait.Context(t)
			if !row.received {
				r.adopter.pullExpires, r.adopter.pullHeartbeat = time.Second, 400*time.Millisecond
			}
			first := publishStored(t, r.owner, r.filters[0], "first")
			lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
			requireNext(t, lost, first, "the message the lost relay takes")
			pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
			if info := waitForAckPending(t, r.adopter, r.session, 1); info.NumWaiting != 0 {
				t.Fatalf("%d requests wait, want none: the lost relay's asked for one message", info.NumWaiting)
			}
			start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(r.heldCopies))
			if err != nil || start.Created || start.HeldThrough != 1 {
				t.Fatalf("restart = %+v, %v; want the consumer kept with the one delivery held", start, err)
			}
			if err := pull.Adopt(ctx, start, r.copiesOf(0, 1)); err != nil {
				t.Fatalf("adopt: %v", err)
			}
			given := requireNext(t, pull, first, "the copy the pull was seeded with")
			want := first
			if row.received {
				if err := given.Ack(); err != nil {
					t.Fatalf("ack the first message: %v", err)
				}
				want = publishStored(t, r.owner, r.filters[0], "second")
				requireNext(t, pull, want, "the message the adopted pull's own request takes")
				waitForAckFloor(t, r.adopter, r.session, first)
			} else {
				testwait.Until(t, "the server's 408 at the end of the adopted pull's own request", func() (string, bool) {
					pull.mu.Lock()
					defer pull.mu.Unlock()
					for _, msg := range pull.queue {
						if status, _ := pullStatus(msg); status == pullStatusExpired {
							return "the pull holds it", true
						}
					}
					return fmt.Sprintf("the pull holds %d answers, none of them a 408", len(pull.queue)), false
				})
			}

			again, err := r.lost.RestartAtFloorDroppingUnfollowed(ctx, r.session, r.filters)
			if err != nil || !again.Created {
				t.Fatalf("another listener's restart = %+v, %v; want the consumer made again at its ack floor", again, err)
			}
			if row.received {
				requireNext(t, pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox)), want, "the new consumer's first delivery, to the other relay's request")
			}
			within, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			msg, err := pull.Next(within)
			if err != nil || msg.StreamSeq != want {
				t.Fatalf("after the consumer was made again the pull handed on %d (%v), want the message stored at %d, which the new consumer delivers as its first", msg.StreamSeq, err, want)
			}
		})
	}
}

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

func TestAnAdoptedPullHandsOnACopiedMessageTheServerDeliversAgain(t *testing.T) {
	t.Parallel()
	r := newAdoptRigAcking(t, "ses_copy_unanswered", time.Second)
	ctx := testwait.Context(t)
	first := publishStored(t, r.owner, r.filters[0], "first")
	lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
	requireNext(t, lost, first, "the message the lost relay takes")
	pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
	if info := waitForAckPending(t, r.adopter, r.session, 1); info.NumWaiting != 0 {
		t.Fatalf("%d requests wait, want none: the lost relay's asked for one message", info.NumWaiting)
	}
	start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(r.heldCopies))
	if err != nil || start.Created || start.HeldThrough != 1 {
		t.Fatalf("restart = %+v, %v; want the consumer kept with the one delivery held", start, err)
	}
	if err := pull.Adopt(ctx, start, r.copiesOf(0, 1)); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	requireNext(t, pull, first, "the copy the pull was seeded with, whose ack or give-back the server never hears")
	within, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	again, err := pull.Next(within)
	if err != nil || again.StreamSeq != first || again.Delivered < 2 {
		t.Fatalf("within 5 s of an ack wait of 1 s the pull handed on %d delivered %d times (%v), want the message stored at %d delivered again", again.StreamSeq, again.Delivered, err, first)
	}
}

func TestAnAdoptedPullAsksAgainAfterTheMessageTheLostRelayGaveBack(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t, "ses_given_back")
	ctx := testwait.Context(t)
	first := publishStored(t, r.owner, r.filters[0], "first")
	lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
	requireNext(t, lost, first, "the message the lost relay takes")
	pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
	if info := waitForAckPending(t, r.adopter, r.session, 1); info.NumWaiting != 0 {
		t.Fatalf("%d requests wait, want none: the lost relay's asked for one message", info.NumWaiting)
	}
	start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(r.heldCopies))
	if err != nil || start.Created || start.HeldThrough != 1 {
		t.Fatalf("restart = %+v, %v; want the consumer kept with the one delivery held", start, err)
	}
	if err := pull.Adopt(ctx, start, r.copiesOf(0, 1)); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	requireNext(t, pull, first, "the copy the pull was seeded with")
	if err := r.owner.Connection().Publish(r.held[1].Reply, []byte("-NAK")); err != nil {
		t.Fatalf("return the message as the stopping relay's pull would: %v", err)
	}
	r.awaitCopy(t, first, 2)
	later := publishStored(t, r.owner, r.filters[0], "later")
	within, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, want := range []uint64{first, later} {
		msg, err := pull.Next(within)
		if err != nil || msg.StreamSeq != want {
			t.Fatalf("within 5 s the pull handed on %d (%v), want the message stored at %d: the given-back message again, then the one stored after it", msg.StreamSeq, err, want)
		}
	}
}

func waitForWaiting(t *testing.T, consumers *SessionConsumers, sessionID string, want int) *jetstream.ConsumerInfo {
	t.Helper()
	ctx := testwait.ReadingContext(t)
	var info *jetstream.ConsumerInfo
	waitUntil(t, fmt.Sprintf("%d pull requests to wait on the consumer of %s", want, sessionID), func() (bool, string) {
		if err := madeAgainOnceBack(ctx, func() (err error) {
			info, err = consumers.Info(ctx, sessionID)
			return err
		}); err != nil {
			t.Fatalf("info: %v", err)
		}
		return info.NumWaiting == want, fmt.Sprintf("%d wait", info.NumWaiting)
	})
	return info
}
