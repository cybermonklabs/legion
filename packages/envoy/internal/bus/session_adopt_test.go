package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// adoptRig is a consumer whose pull requests a lost relay sent on one inbox (PullInbox), the
// relay that adopts them, and the copies of what the server delivers on that inbox.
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
	uri := testnats.URL(t)
	owner, adopter := sessionConsumersThrough(t, uri, uri)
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
	if _, err := adopter.SubscribeCopies(r.inbox+".*", r.copies); err != nil {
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

// heldCopies answers whether the rig holds a copy of each delivery above from and no greater than
// through, as a RestartAdopting held does.
func (r *adoptRig) heldCopies(ctx context.Context, pending PendingDeliveries) bool {
	from, through := pending.FloorConsumer, pending.LastConsumer
	waited := time.After(time.Second)
	for {
		complete := true
		for seq := from + 1; seq <= through; seq++ {
			complete = complete && r.held[seq] != nil
		}
		if complete {
			return true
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

// awaitCopy waits for a copy of the message stored at seq delivered for the delivered-th time.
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
			if start.Created != row.wantCreated || start.HeldThrough != row.wantHeld || start.Requeued != row.wantRequeued {
				t.Fatalf("restart = created %v, held through %d, requeued %d; want created %v, held through %d, requeued %d",
					start.Created, start.HeldThrough, start.Requeued, row.wantCreated, row.wantHeld, row.wantRequeued)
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

func TestASeededPullHandsOnEachMessageOnce(t *testing.T) {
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
	requireNext(t, pull, later, "the message stored after the restart, not the returned first one again")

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
