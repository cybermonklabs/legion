//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

var testDeliveredPost = listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: "8f14e45f-ceea-467a-9c1e-000000000001"}

func TestDelivery(target conversations.ResolvedMention, route string) conversations.PreparedDeliveryForTest {
	return *conversations.NewPreparedDeliveryForTest(*conversations.NewResolvedDeliveryForTest(conversations.ResolvedDeliveryFieldsForTest{
		Target: target, Route: route, Post: testDeliveredPost, Body: "body", IdempotencyKey: "m1:steer",
		Wanted: contracts.ExpectsReplyOptional, Frame: []byte(`{}`),
	}))
}
