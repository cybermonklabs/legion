package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestADurableTheServerRemovedTakesNoMessageStoredBeforeItsCreateAgain: a listener durable that
// the server removed (its 7-day inactivity removal, or an operator's delete) is created again by
// the monitor's rebuild at deliver policy new, as main's #4194 creates it in the fixed mode, so
// it takes no message the stream stored before that create: it reports no wake and forwards no
// role message for any of them a second time. Here the durable's handler takes and acknowledges
// two messages, the server removes the durable's current, and the rebuild creates it again. The
// durable the rebuild created has delivered or holds no more messages than the stream stored
// after the removal. The fixed mode's row is the control: its rebuild creates the fixed name at
// deliver policy new.
func TestADurableTheServerRemovedTakesNoMessageStoredBeforeItsCreateAgain(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			r := newDurableRig(t, mode)
			taken := make(chan uint64, 64)
			r.bindWith(t, func(msg *natsgo.Msg) {
				if meta, err := msg.Metadata(); err == nil {
					taken <- meta.Sequence.Stream
				}
				_ = msg.Ack()
			})
			var last uint64
			for _, body := range []string{"one", "two"} {
				ack, err := r.client.JS().Publish(contracts.LegacyAgentSubject("ses_durable_removed_"+body), []byte(body))
				if err != nil {
					t.Fatalf("store the message %s: %v", body, err)
				}
				if seq := testwait.Receive(t, "the durable's handler to take the message "+body, taken); seq != ack.Sequence {
					t.Fatalf("the durable's handler took the message at %d, want %d", seq, ack.Sequence)
				}
				last = ack.Sequence
			}
			name := r.durable
			if mode == consumernames.ModeFresh {
				name = r.current(t)
			}
			awaitDurableState(t, r.client, name, 0, last)
			r.removeFromOutside(t, name)
			before, err := r.client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			r.rebuild(t)
			again := r.durable
			if mode == consumernames.ModeFresh {
				again = r.current(t)
			}
			info, err := r.client.JS().ConsumerInfo(bus.Stream, again)
			if err != nil {
				t.Fatalf("read the durable %s the rebuild created: %v", again, err)
			}
			after, err := r.client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if held, since := info.Delivered.Consumer+info.NumPending, after.State.LastSeq-before.State.LastSeq; held > since {
				t.Fatalf("the durable %s the rebuild created after the server removed %s (deliver policy %s, start %d) has delivered %d messages and holds %d to deliver, %d in all, where the stream stored %d after the removal; want no more than those: it takes again messages stored before its create",
					again, name, deliverPolicyName(info.Config.DeliverPolicy), info.Config.OptStartSeq, info.Delivered.Consumer, info.NumPending, held, since)
			}
		})
	}
}
