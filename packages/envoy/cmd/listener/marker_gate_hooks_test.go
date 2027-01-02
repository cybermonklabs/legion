//go:build testhooks

package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
)

func TestARegistrationAfterAReconnectReadsTheMarkerItself(t *testing.T) {
	t.Parallel()
	const markerRead = "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
	for _, tc := range []struct {
		name       string
		unreadable bool
	}{
		{name: "a sentinel that says not converted"},
		{name: "control: a sentinel the listener cannot read", unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			url := testnats.URL(t)
			admin := testnats.Connect(t, url)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(ctx, admin, bustest.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatalf("create the selection bucket: %v", err)
			}
			client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
			if err != nil {
				t.Fatalf("connect the listener: %v", err)
			}
			t.Cleanup(client.Close)
			relay := startSubjectStallRelay(t, url)
			rig := newSessionConsumerRigWithConnections(t, client, url, relay.relayed, nil, nil)
			holdRouteBounds(rig.deps)
			consumers := rig.deps.consumers.consumers
			consumers.GateOnMarker(func(err error) { t.Errorf("the reconnect stopped the listener: %v", err) })
			if err := consumers.ReadMarker(ctx); err != nil {
				t.Fatalf("the start's read of a store the cutover has not converted = %v", err)
			}
			if tc.unreadable {
				storeStreamInfoOverTheSentinel(t, admin)
			}
			relay.stallFirst(1, markerRead)
			if err := consumers.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the session consumers' connection: %v", err)
			}
			testwait.Next(t, "the relay to drop the reconnect hook's read of the marker", &relay.swallowed, func(subject string) bool {
				return subject == markerRead
			})

			const sessionID = "ses_marker_after_reconnect"
			body := consumerRegistration(sessionID, "epoch-1")
			if tc.unreadable {
				refused := rig.refusedSubscribe(t, body)
				refused.requireRefused(t, http.StatusServiceUnavailable, refusal.ConsumerError.String())
				if !strings.Contains(refused.Error, consumernames.SentinelKey) {
					t.Fatalf("the refusal over an unreadable sentinel = %s; want it naming the marker %s", refused.raw, consumernames.SentinelKey)
				}
				rig.requireNothingWritten(t, sessionID)
				if info, err := rig.consumers.Info(ctx, sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
					t.Fatalf("the consumer of %s after the refusal = %+v (%v); want none", sessionID, info, err)
				}
				return
			}
			answer := rig.subscribe(t, body)
			if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
				t.Fatalf("the registration after the reconnect = %s; want consumer delivery", answer.raw)
			}
			if _, err := rig.consumers.Info(ctx, sessionID); err != nil {
				t.Fatalf("the consumer of %s after the registration: %v", sessionID, err)
			}
		})
	}
}
