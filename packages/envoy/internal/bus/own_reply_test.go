//go:build unix

package bus_test

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

// TestAStoppedSessionAccessServiceTakesNoRequestAfterAReconnect: control: let stop end the subscription and leave it
// registered with its client.
func TestAStoppedSessionAccessServiceTakesNoRequestAfterAReconnect(t *testing.T) {
	t.Parallel()
	stopped := keptClient(t)
	restored := make(chan struct{}, 1)
	stopped.AddReconnectHook(func(context.Context, *nats.Conn) error {
		select {
		case restored <- struct{}{}:
		default:
		}
		return nil
	})
	handle := func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	}
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), stopped, handle)
	require.NoError(t, err)
	stop()
	require.NoError(t, stopped.Connection().ForceReconnect())
	testwait.Receive(t, "the stopped service's client to have restored its subscriptions", restored)
	require.NoError(t, stopped.Connection().Flush())

	asker := connectTo(t, stopped)
	access := bus.NewDispatchSessionAccess(asker)
	_, err = access.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "asking"})
	require.ErrorIs(t, err, nats.ErrNoResponders, "with the one service stopped")

	again, err := bus.ServeDispatchSessionAccess(t.Context(), stopped, handle)
	require.NoError(t, err, "the client takes a new service")
	t.Cleanup(again)
	require.NoError(t, stopped.Connection().Flush())
	answer, err := access.Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: "asking"})
	require.NoError(t, err)
	require.True(t, answer.Allowed)
}

func connectTo(t *testing.T, client *bus.Client) *bus.Client {
	t.Helper()
	other, err := bus.Connect([]string{client.Connection().ConnectedUrl()})
	require.NoError(t, err)
	t.Cleanup(other.Close)
	return other
}
