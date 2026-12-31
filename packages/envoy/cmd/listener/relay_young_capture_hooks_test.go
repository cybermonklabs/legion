//go:build testhooks

package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A relay whose capture of the lineage's relay inbox is younger than a pull request's life adopts
// nothing, and a pull request that an ended relay left on that inbox takes no message from it. The
// restart ends this pod's interest in the request before it reads the consumer, and where another
// pod's capture still keeps the request, its pull subscribes to the inbox before that read. It
// keeps the consumer, and its pull hands on the message, whether the request took it after the
// burst's list (listed) or while the restart held its read (full path). Where a message the request
// took awaits an ack and only this pod's capture kept the request, the restart keeps the consumer
// and puts that message back, as a relay off the lineage does (pending).
func TestARelayOnAYoungCaptureLosesNoMessageToARequestLeftOnItsInbox(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		listed  bool
		standby bool
		pending bool
	}{
		{name: "listed: the request takes the message after the list", listed: true},
		{name: "full path: the request could take the message while the restart holds its read"},
		{name: "full path: another pod's capture keeps the request, which takes the message while the restart holds its read", standby: true},
		{name: "pending: the request took a message that awaits an ack, and only this pod's capture keeps the request", pending: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, fake := newRelayRigUnownedOnFakeClock(t)
			const sessionID = "ses_young_capture"
			ctx := testwait.Context(t)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
			consumer, _ := bus.SessionConsumerName(sessionID)
			if rig.relays.capture == nil {
				t.Fatal("UNKNOWN: the relays hold no capture")
			}
			rig.relays.capture.follow(captureTestToken, time.Now())
			rig.relays.capture.want(consumer, true)
			if err := rig.deps.consumers.consumers.ReadDelivered(ctx); err != nil {
				t.Fatalf("flush the capture's subscription: %v", err)
			}
			_, inbox, adopt := rig.relays.relayInbox(sessionID)
			if inbox == "" || adopt {
				t.Fatalf("UNKNOWN: the relay pulls on inbox %q, adopting %v; want the lineage's inbox and a capture too young to adopt", inbox, adopt)
			}

			var seq uint64
			options := []bus.PullOption{bus.PullInbox(inbox)}
			if row.pending {
				options = append(options, bus.PullRequeued(2))
			}
			left, err := rig.consumers.Pull(ctx, sessionID, consumer, options...)
			if err != nil {
				t.Fatalf("pull as the ended relay did: %v", err)
			}
			if row.pending {
				_, seq = rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
				awaitAckState(t, rig.consumers, sessionID, 1, 0)
			}
			if err := left.Detach(ctx); err != nil {
				t.Fatalf("detach the ended relay's pull: %v", err)
			}
			if info, err := rig.consumers.Info(ctx, sessionID); err != nil || info.NumWaiting != 1 {
				t.Fatalf("UNKNOWN: after the ended relay's pull detached, the consumer = %+v, %v; want its request waiting, kept by the capture's subscription", info, err)
			}
			if row.standby {
				standby, err := rig.harness.client.Conn.Subscribe(inbox+".*", func(*nats.Msg) {})
				if err != nil {
					t.Fatalf("subscribe as another pod's capture: %v", err)
				}
				t.Cleanup(func() { _ = standby.Unsubscribe() })
				if err := rig.harness.client.Conn.Flush(); err != nil {
					t.Fatalf("flush the other pod's capture: %v", err)
				}
			}

			run := &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
			type restarted struct {
				start bus.SessionConsumerStart
				pull  *bus.SessionPull
			}
			ended := make(chan restarted, 1)
			if row.listed {
				asked, listedAt := fake.Now(), rig.deps.consumers.mark()
				listed, whole := rig.relays.listConsumers()
				if !whole || listed[sessionID] == nil {
					t.Fatalf("UNKNOWN: the relays' list is whole %v and holds the session's consumer %v; want both", whole, listed[sessionID] != nil)
				}
				_, seq = rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
				awaitAckState(t, rig.consumers, sessionID, 1, 0)
				run.listed, run.listedAt, run.listAsked = listed[sessionID], listedAt, asked
				start, pull, _ := rig.relays.restart(ctx, run)
				ended <- restarted{start, pull}
			} else if row.pending {
				start, pull, _ := rig.relays.restart(ctx, run)
				ended <- restarted{start, pull}
			} else {
				reached, release := make(chan struct{}), make(chan struct{})
				free := sync.OnceFunc(func() { close(release) })
				t.Cleanup(free)
				reach := sync.OnceFunc(func() { close(reached) })
				rig.deps.consumers.consumers.SetKeepHold(func(context.Context) error {
					reach()
					<-release
					return nil
				})
				go func() {
					start, pull, _ := rig.relays.restart(ctx, run)
					ended <- restarted{start, pull}
				}()
				select {
				case <-reached:
				case r := <-ended:
					t.Fatalf("the restart ended with %+v before it kept the consumer, want it held after its read", r.start)
				case <-ctx.Done():
					t.Fatal("the restart never reached its keep")
				}
				_, seq = rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
				free()
			}
			r := testwait.Receive(t, "the relay's restart to end", ended)
			if r.pull == nil || r.start.Created {
				t.Fatalf("the restart answered %+v with pull %v, want the consumer kept and a pull", r.start, r.pull != nil)
			}
			t.Cleanup(r.pull.Stop)
			within, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if msg, err := r.pull.Next(within); err != nil || msg.StreamSeq != seq {
				t.Fatalf("the restarted pull handed on %d (%v), want the message stored at %d", msg.StreamSeq, err, seq)
			}
		})
	}
}
