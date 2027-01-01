//go:build unix

package envoybus_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

//nolint:paralleltest // The request must answer before the held handshake's five-second timeout.
func TestADispatchRequestEndsAtItsDeadlineDuringAHeldHandshake(t *testing.T) {
	_, url := testnats.StartConfig(t, "", nil, true)
	hold := testnats.StartHandshakeHold(t, url)
	client := connectSessions(t, hold.URL(), "")
	t.Cleanup(hold.Release)
	require.NoError(t, client.AwaitReplies(testwait.Context(t)))
	testwait.Receive(t, "the reconnect's handshake to be held", hold.Hold())
	for _, operation := range []string{"Follows", "Resolve"} {
		err := testnats.AnswersWithin(t, 4*time.Second, operation+" during the held handshake", func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			if operation == "Follows" {
				_, err := client.Follows(ctx, "notifications.example")
				return err
			}
			_, err := client.Resolve(ctx, listenerwire.SendsResolveRequest{SessionID: "ses_a"})
			return err
		})[0]
		var unavailable *envoybus.ErrUnavailable
		require.ErrorAs(t, err, &unavailable)
	}
}

//nolint:paralleltest // It finds its own reconnecting request among the process's goroutines.
func TestADispatchRequestThatMeetsAReconnectWaitsForTheNewProbe(t *testing.T) {
	hub := testnats.StartGranted(t)
	service := testnats.Connect(t, hub.AdminURL)
	subject, err := native.DispatchEndpointSubject(native.DispatchEndpointInterestsList, dispatchIdentity)
	require.NoError(t, err)
	heard := make(chan string, 32)
	_, err = service.Subscribe(subject, func(request *nats.Msg) {
		names := listenerwire.ReadDispatchRequestNames(request.Data)
		heard <- names.RequestID
		_ = request.Respond([]byte(fmt.Sprintf(`{"request_id":%q,"outcome":"interests","interests":[]}`, names.RequestID)))
	})
	require.NoError(t, err)
	require.NoError(t, service.Flush())
	hold := testnats.StartHandshakeHold(t, hub.AdminURL)
	client := connectSessions(t, hold.URL(), "")
	t.Cleanup(hold.Release)
	require.NoError(t, client.AwaitReplies(testwait.Context(t)))
	for range 20 {
		testwait.Receive(t, "the new connection to reach its held handshake", hold.Hold())
		testwait.Eventually(t, "the requester to observe the old connection's end", func() bool {
			return len(goroutinetest.Running("bus.awaitConnected")) != 0
		})
		answered := make(chan error, 1)
		go func() {
			_, err := client.Follows(testwait.Context(t), "notifications.example")
			answered <- err
		}()
		testwait.Eventually(t, "the request to wait for the new connection's probe", func() bool {
			return len(goroutinetest.Running("awaitConfirmed")) != 0
		})
		require.Empty(t, heard)
		hold.Release()
		require.NoError(t, testwait.Receive(t, "the new connection's request to return", answered))
		require.NotEmpty(t, testwait.Receive(t, "one request on the new connection", heard))
		require.Empty(t, heard, "a request must not be repeated by the client")
	}
}

func TestDispatchRefusesAnOversizedRequestBeforeItActs(t *testing.T) {
	t.Parallel()
	hub := testnats.StartGranted(t)
	service := testnats.Connect(t, hub.AdminURL)
	heard := make(chan struct{}, 1)
	_, err := service.Subscribe("envoy.>", func(*nats.Msg) { heard <- struct{}{} })
	require.NoError(t, err)
	require.NoError(t, service.Flush())
	client := connectSessions(t, hub.AdminURL, "")
	_, err = client.Follows(testwait.Context(t), strings.Repeat("x", 2<<20))
	require.ErrorIs(t, err, envoybus.ErrTooLarge)
	_, err = client.Resolve(testwait.Context(t), listenerwire.SendsResolveRequest{SessionID: strings.Repeat("x", 2<<20)})
	require.ErrorIs(t, err, envoybus.ErrTooLarge)
	var maybe *envoybus.ErrMayHaveActed
	require.NotErrorAs(t, err, &maybe)
	require.Empty(t, heard)
	for _, prefix := range []string{"", "has space"} {
		client, err := envoybus.ConnectDispatchSessions(t.Name(), []string{hub.AdminURL}, testnats.SeedOnly(""), prefix, dispatchIdentity)
		require.Error(t, err)
		require.Nil(t, client)
	}
}

//nolint:paralleltest // It finds its own waiting request among the goroutines of the process.
func TestClosingAnUnsentResolveDoesNotReportAnAct(t *testing.T) {
	hub := testnats.StartGranted(t)
	link := testnats.StartProxy(t, hub.AdminURL)
	link.Cut()
	client := connectSessions(t, link.URL(), "")
	answered := make(chan error, 1)
	go func() {
		_, err := client.Resolve(testwait.Context(t), listenerwire.SendsResolveRequest{SessionID: "ses_a"})
		answered <- err
	}()
	testwait.Eventually(t, "the unsent Resolve to wait for its connection", func() bool {
		return len(goroutinetest.Running("awaitConfirmed")) != 0
	})
	client.Close()
	var unavailable *envoybus.ErrUnavailable
	require.ErrorAs(t, testwait.Receive(t, "the unsent Resolve to end with the close", answered), &unavailable)
}
