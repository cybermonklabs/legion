//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func GetDeliveryTimeline(t *testing.T, database *store.Store, query string) delivery.DeliveryTimelineResponse {
	t.Helper()
	return DecodeDeliveryBody[delivery.DeliveryTimelineResponse](t, database, core.DeliveryLiveTimelineForTest, query)
}
