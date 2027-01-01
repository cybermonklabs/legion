//go:build unix

package bus_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The server delivers a stored message on any address that a push consumer names, and the message keeps the subject that
// it is stored under.
func TestARequestTakesNoStoredMessageForItsAnswer(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	conn := client.Connection()
	const bucket, asked = "forged", "envoy.test.own_reply.asked"
	_, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	service, err := conn.Subscribe(asked, func(request *nats.Msg) {
		seen, err := conn.SubscribeSync(request.Reply)
		if err != nil {
			t.Error(err)
			return
		}
		forger := testnats.ForgeReplies(t, conn, bucket, request.Reply, []byte("forged"), 1)
		forger.Deliver(t)
		forger.RequireAccepted(t)
		forged, err := seen.NextMsgWithContext(testwait.Context(t))
		if err != nil || forged.Subject == request.Reply {
			t.Errorf("the stored message on the request's address = %+v, %v; want it under its stream subject", forged, err)
		}
		_ = request.Respond([]byte("answered"))
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Unsubscribe() })
	answer, err := bus.TransferReads(client).Requests.RequestWithContext(testwait.Context(t), asked, nil)
	require.NoError(t, err)
	require.Equal(t, "answered", string(answer.Data))
}
