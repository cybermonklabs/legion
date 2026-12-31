//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func GetDeliveryTimeline(t *testing.T, database *store.Store, query string) delivery.DeliveryTimelineResponse {
	t.Helper()
	return DecodeDeliveryBody[delivery.DeliveryTimelineResponse](t, database, core.DeliveryLiveTimelineForTest, query)
}
