//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func SubscribeRelay(t *testing.T, relay *api.EventStreamRelayForTest) (<-chan api.RelayedEventForTest, func(), int64) {
	t.Helper()
	subscription, err := api.EventStreamRelaySubscribeForTest(relay, store.WithSystemWork(context.Background()), api.LiveEventsBufferForTest)
	if err != nil {
		t.Fatalf("subscribe to the relay: %v", err)
	}
	testcleanup.Add(t, api.RelaySubscriptionCancelForTest(&subscription))
	return api.RelaySubscriptionEventsForTest(&subscription), api.RelaySubscriptionCancelForTest(&subscription), api.RelaySubscriptionHeadForTest(&subscription)
}

func RelayPublished(relay *api.EventStreamRelayForTest) int64 {
	api.EventStreamRelayMuForTest(relay).Lock()
	defer api.EventStreamRelayMuForTest(relay).Unlock()
	if api.EventStreamRelayGenerationForTest(relay) == nil {
		return 0
	}
	return api.RelayGenerationCursorForTest(api.EventStreamRelayGenerationForTest(relay))
}

func RecordRelayDials(relay *api.EventStreamRelayForTest, deps api.Deps) *apitest.ListenerDials {
	dials := &apitest.ListenerDials{}
	(*api.EventStreamRelayDialForTest(relay)) = dials.Wrap(deps.Store.Pool.Listener)
	return dials
}

func RelaySubscribers(relay *api.EventStreamRelayForTest) int {
	api.EventStreamRelayMuForTest(relay).Lock()
	defer api.EventStreamRelayMuForTest(relay).Unlock()
	if api.EventStreamRelayGenerationForTest(relay) == nil {
		return 0
	}
	return api.RelayGenerationStreamForTest(api.EventStreamRelayGenerationForTest(relay)).SubscriberCount()
}
