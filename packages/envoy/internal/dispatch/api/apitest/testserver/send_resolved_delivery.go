//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/listenerwire"
)

var testDeliveredPost = listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: "8f14e45f-ceea-467a-9c1e-000000000001"}

func TestDelivery(target api.ResolvedMention, route string) api.PreparedDeliveryForTest {
	return *api.NewPreparedDeliveryForTest(*api.NewResolvedDeliveryForTest(api.ResolvedDeliveryFieldsForTest{
		Target: target, Route: route, Post: testDeliveredPost, Body: "body", IdempotencyKey: "m1:steer",
		Wanted: contracts.ExpectsReplyOptional, Frame: []byte(`{}`),
		ControllerDelivery: contracts.ControllerDeliveryDeliberate,
	}))
}
