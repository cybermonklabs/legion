package main

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A session answers the message that its relay is paused on, and the listener stops before the relay
// has read whether the consumer still holds that message. The stop waits for the read, so the message
// does not come again from the next listener. Control: a stop that waits for nothing ends the read,
// and the message stays unconfirmed.
func TestACleanStopSettlesAnAnsweredProbe(t *testing.T) {
	t.Parallel()
	for _, leased := range []bool{true, false} {
		t.Run(fmt.Sprintf("with a lease: %t", leased), func(t *testing.T) {
			t.Parallel()
			rig := newOutcomeRig(t)
			const sessionID = "ses_clean_stop_probe"
			reading := make(chan struct{}, 1)
			rig.relays.probeIncarnationRead = func(ctx context.Context, _ *relayRun, _ *relayFrame) (*jetstream.ConsumerInfo, *bus.StreamValue, probeIncarnation) {
				reading <- struct{}{}
				for ctx.Err() == nil {
					if slices.ContainsFunc(rig.fake.Armed(), rig.fake.Now().Add(handBackProbesWait).Equal) {
						return nil, nil, probeMatches
					}
					time.Sleep(time.Millisecond)
				}
				return nil, nil, probeUnknown
			}
			receiver := newReceiverRig(t, rig.url, rig.relays.machineID, "pod-stopping", func(_ context.Context, msg *natsgo.Msg) {
				_ = msg.Ack()
			}, testReceiveTiming(), patientLeaseTiming())
			receiver.receiver.relays = rig.relays
			if leased {
				receiver.lease.Start(context.Background(), nil)
			} else {
				receiver.receiver.lease = nil
			}
			receiver.receiver.Start(nil)
			receiver.awaitState(t, receiveActive, 10*time.Second)
			standIn := startSessionStandIn(t, rig.url, sessionID, nil)
			rig.register(t, sessionID)
			rig.awaitStarted(t, sessionID)
			paused, _ := rig.pauseOn(t, standIn, sessionID)
			if held := rig.sessionConsumer(t, sessionID).NumAckPending; held != 1 {
				t.Fatalf("UNKNOWN: the paused relay's consumer holds %d unconfirmed messages, want 1", held)
			}

			standIn.reply(paused, bus.RelayReplyDone)
			testwait.Receive(t, "the relay to read whether its paused message still stands", reading)
			testwait.Receive(t, "the clean stop to return", startStopWrites(t, receiver))
			testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the answered message to be confirmed", func() bool {
				return rig.sessionConsumer(t, sessionID).NumAckPending == 0
			})
		})
	}
}
