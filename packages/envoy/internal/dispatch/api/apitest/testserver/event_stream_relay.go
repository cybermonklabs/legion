//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func SubscribeRelay(t *testing.T, relay *core.EventStreamRelayForTest) (<-chan core.RelayedEventForTest, func(), int64) {
	t.Helper()
	subscription, err := core.EventStreamRelaySubscribeForTest(relay, store.WithSystemWork(context.Background()), api.LiveEventsBufferForTest)
	if err != nil {
		t.Fatalf("subscribe to the relay: %v", err)
	}
	testcleanup.Add(t, core.RelaySubscriptionCancelForTest(&subscription))
	return core.RelaySubscriptionEventsForTest(&subscription), core.RelaySubscriptionCancelForTest(&subscription), core.RelaySubscriptionHeadForTest(&subscription)
}

func RelayPublished(relay *core.EventStreamRelayForTest) int64 {
	core.EventStreamRelayMuForTest(relay).Lock()
	defer core.EventStreamRelayMuForTest(relay).Unlock()
	if core.EventStreamRelayGenerationForTest(relay) == nil {
		return 0
	}
	return core.RelayGenerationCursorForTest(core.EventStreamRelayGenerationForTest(relay))
}

func RecordRelayDials(relay *core.EventStreamRelayForTest, deps core.Deps) *apitest.ListenerDials {
	dials := &apitest.ListenerDials{}
	(*core.EventStreamRelayDialForTest(relay)) = dials.Wrap(deps.Store.Pool.Listener)
	return dials
}

func RelaySubscribers(relay *core.EventStreamRelayForTest) int {
	core.EventStreamRelayMuForTest(relay).Lock()
	defer core.EventStreamRelayMuForTest(relay).Unlock()
	if core.EventStreamRelayGenerationForTest(relay) == nil {
		return 0
	}
	return core.RelayGenerationStreamForTest(core.EventStreamRelayGenerationForTest(relay)).SubscriberCount()
}
