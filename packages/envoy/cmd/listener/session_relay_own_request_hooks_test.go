//go:build testhooks

package main

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The server can keep its end of a lost connection, and with it the old pull's request. Where the
// term ended meanwhile, the next term's relay of the same listener must not leave that request the
// session's next message.
func TestTheNextTermDropsAPullRequestThatThisListenerLost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		atHandOver, end func(t *testing.T, rig *termEndRig)
	}{
		{
			name: "the link came back before the hand-over, which the server confirms on the new connection",
			atHandOver: func(t *testing.T, rig *termEndRig) {
				rig.link.KeepServerEnds()
				conn := rig.pulling.Connection()
				before := conn.Stats().Reconnects
				if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
					t.Errorf("reconnect the session-consumer connection: %v", err)
				}
				if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool { return conn.IsConnected() && conn.Stats().Reconnects > before }) {
					t.Error("the session-consumer connection did not come back")
				}
			},
			end: func(*testing.T, *termEndRig) {},
		},
		{
			name:       "the server never confirmed the hand-over, and the link is lost after it",
			atHandOver: func(_ *testing.T, rig *termEndRig) { rig.link.Freeze() },
			end: func(_ *testing.T, rig *termEndRig) {
				rig.link.ForgetClients()
				rig.link.Restore()
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTermEndRig(t, func(rig *termEndRig) { row.atHandOver(t, rig) })
			rig.endTerm(t)
			row.end(t, rig)
			before := rig.consumer(t, "the lost pull's request to wait alone", waitingRequests(1))

			rig.relays.setOwned(endlessTerm())
			after := rig.consumer(t, "the next term's relay to pull", func(info *jetstream.ConsumerInfo) bool {
				return info.NumWaiting == 2 || info.NumWaiting == 1 && !info.Created.Equal(before.Created)
			})
			item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(rig.sessionID))
			requireFrames(t, rig.standIn.collect(t, 1, bus.SessionConsumerAckWait/3), item)
			if after.Created.Equal(before.Created) {
				t.Errorf("the next term kept the consumer of %s beside the lost pull's request", before.Created)
			}
		})
	}
}
