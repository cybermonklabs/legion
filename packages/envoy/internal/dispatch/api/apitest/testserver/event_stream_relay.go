//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events/relaytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func SubscribeRelay(t *testing.T, relay *events.EventStreamRelay) (<-chan events.RelayedEvent, func(), int64) {
	t.Helper()
	subscription, err := relay.Subscribe(context.Background(), access.LiveEventsBufferForTest)
	if err != nil {
		t.Fatalf("subscribe to the relay: %v", err)
	}
	testcleanup.Add(t, subscription.Cancel)
	return subscription.Events, subscription.Cancel, subscription.Head
}

func RelayPublished(relay *events.EventStreamRelay) int64 { return relay.StateForTest().Published }

func RecordRelayDials(relay *events.EventStreamRelay, deps core.Deps) *relaytest.ListenerDials {
	dials := &relaytest.ListenerDials{}
	relay.DialForTest(dials.Wrap(deps.Store.Pool.Listener))
	return dials
}

func RelaySubscribers(relay *events.EventStreamRelay) int { return relay.StateForTest().Subscribers }
