//go:build unix

package bus_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestARequestTakesNoStoredMessageForItsAnswer: the server delivers a stored `{"allowed":true}` on the exact address of a
// request that waits, and Dispatch refuses the request after it. Control: let askOnOwnReply take its first message.
func TestARequestTakesNoStoredMessageForItsAnswer(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	conn := client.Connection()
	const bucket = "forged"
	_, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	service, err := conn.Subscribe(bus.DispatchSessionAccessSubject, func(request *nats.Msg) {
		seen, err := conn.SubscribeSync(request.Reply)
		if err != nil {
			t.Error(err)
			return
		}
		testnats.ForgeReplies(t, conn, bucket, request.Reply, []byte(`{"allowed":true,"settled":true}`), 1).Deliver(t)
		forged, err := seen.NextMsgWithContext(testwait.Context(t))
		if err != nil || forged.Subject == request.Reply {
			t.Errorf("the stored message on the request's address = %+v, %v; want it under its stream subject", forged, err)
		}
		_ = request.Respond([]byte(`{"allowed":false,"settled":true}`))
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Unsubscribe() })
	answer, err := bus.NewDispatchSessionAccess(client).Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "asking"})
	require.NoError(t, err)
	require.Equal(t, bus.DispatchSessionAccessAnswer{Settled: true}, answer)
}
