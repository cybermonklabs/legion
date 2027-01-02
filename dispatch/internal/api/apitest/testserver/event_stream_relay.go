//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/access"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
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

func RelaySubscribers(relay *events.EventStreamRelay) int { return relay.StateForTest().Subscribers }
