//go:build unix

package bus_test

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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

func TestReplyAddressesShareNothingPastTheirPrefix(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	const subject = "envoy.test.own_reply.addresses"
	asked := make(chan string, 16)
	service, err := client.Connection().Subscribe(subject, func(request *nats.Msg) {
		asked <- request.Reply
		_ = request.Respond([]byte("answered"))
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = service.Unsubscribe() })
	requests := bus.TransferReads(client).Requests
	var shared string
	for n := range cap(asked) {
		_, err := requests.RequestWithContext(testwait.Context(t), subject, nil)
		require.NoError(t, err)
		reply := testwait.Receive(t, "the request's reply address", asked)
		require.Len(t, strings.TrimPrefix(reply, bus.TransferReplyPrefix), 26, "%q ends in the 26 characters of 128 random bits", reply)
		if n == 0 {
			shared = reply
		}
		for !strings.HasPrefix(reply, shared) {
			shared = shared[:len(shared)-1]
		}
	}
	require.Equal(t, bus.TransferReplyPrefix, shared, "what the reply addresses share")
}
