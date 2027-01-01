package main

import (
	"bufio"
	"context"
	"io"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// The floor-only process of the way back runs under exactly the cluster listener's grant. It prints
// ready only after the server accepted its floor subscription, sends no request of its own, answers
// Dispatch's request under exactly Dispatch's grant, and leaves the session consumer's ack floor and
// delivered sequence as they were. Without the grant's floor subscription it never prints ready and
// exits 1.
func TestTheFloorOnlyProcessAnswersUnderTheListenerGrantAndMovesNoConsumer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		drops string
	}{
		{name: "listener grant"},
		{name: "without the floor subscription", drops: bus.HistoricalMailFloorSubject + " " + bus.HistoricalMailFloorQueue},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			const machine, session = "floor-only", "ses_floor_only_mailbox"
			listenerSeed, listenerPublic := testnats.User(t)
			dispatchSeed, dispatchPublic := testnats.User(t)
			asUser := func(key string, grant natsgrant.Permissions) testnats.GrantedUser {
				return testnats.GrantedUser{Public: key, Grant: testnats.Grant{
					Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
					Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
				}}
			}
			listenerGrant := natsgrant.Listener(machine, storeWords)
			listenerGrant.Subscribe = slices.DeleteFunc(slices.Clone(listenerGrant.Subscribe), func(entry string) bool { return entry == row.drops })
			server := testnats.StartGranted(t, asUser(listenerPublic, listenerGrant), asUser(dispatchPublic, natsgrant.Dispatch(machine, storeWords)))
			bustest.ProvisionURL(t, server.AdminURL, 1)
			admin := bustest.Client(t, server.AdminURL, answeredClient(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
			js, err := jetstream.New(admin.Conn)
			require.NoError(t, err)
			name, ok := bus.SessionConsumerName(session)
			require.True(t, ok)
			mailbox, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
				Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: contracts.LegacyAgentSubject(session),
			})
			require.NoError(t, err)
			for range 2 {
				_, err := js.Publish(ctx, contracts.LegacyAgentSubject(session), []byte(`{"source":"agent"}`))
				require.NoError(t, err)
			}
			first, err := mailbox.Next(jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
			require.NoError(t, err)
			require.NoError(t, first.DoubleAck(ctx))
			before, err := mailbox.Info(ctx)
			require.NoError(t, err)

			listener := bustest.Client(t, server.URL(), answeredClient(t, bus.WithEnvironment(testnats.SeedOnly(listenerSeed)))...)
			serving, stop := context.WithCancel(ctx)
			defer stop()
			reader, writer := io.Pipe()
			lines := make(chan string, 4)
			go func() {
				scanner := bufio.NewScanner(reader)
				for scanner.Scan() {
					lines <- scanner.Text()
				}
				close(lines)
			}()
			exited := make(chan int, 1)
			go func() {
				code := serveHistoricalMailFloorOnly(serving, listener, writer, io.Discard)
				_ = writer.Close()
				exited <- code
			}()
			if row.drops != "" {
				require.Equal(t, 1, testwait.Receive(t, "the floor-only process's exit without its floor subscription", exited))
				for line := range lines {
					require.NotEqual(t, historicalMailFloorReady, line, "the floor-only process printed ready without its floor subscription")
				}
				return
			}
			require.Equal(t, historicalMailFloorReady, testwait.Receive(t, "the floor-only process's ready line", lines))

			dispatch := bustest.Client(t, server.URL(), answeredClient(t, bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)))...)
			streamID, err := dispatch.StreamID(ctx)
			require.NoError(t, err)
			floor, err := dispatch.RequestHistoricalMailboxFloor(ctx, bus.HistoricalMailFloorRequest{
				StreamID: streamID, SessionID: session, Last: before.Delivered.Stream + 1,
			})
			require.NoError(t, err)
			require.Equal(t, "consumer", floor.Source)
			after, err := mailbox.Info(ctx)
			require.NoError(t, err)
			require.Equal(t, before.AckFloor, after.AckFloor, "the floor-only process moved the ack floor")
			require.Equal(t, before.Delivered, after.Delivered, "the floor-only process moved the delivered sequence")
			stop()
			require.Equal(t, 0, testwait.Receive(t, "the floor-only process's exit", exited))
		})
	}
}

// A cluster listener answers Dispatch's question about a session mailbox's floor. An edge listener,
// a host listener and the listener beside Dispatch hold no session consumer's calls, so they leave
// the question unanswered.
func TestOnlyAClusterListenerAnswersTheHistoricalMailboxFloor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		cfg     config.Service
		edge    *edgeGrant
		answers bool
	}{
		{name: "cluster", answers: true},
		{name: "edge", edge: &edgeGrant{}},
		{name: "host", cfg: config.Service{HostListener: true}},
		{name: "beside Dispatch", cfg: config.Service{NoSessionConsumerGrant: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			_, url := testnats.Start(t)
			bustest.ProvisionURL(t, url, 1)
			listener := bustest.Client(t, url, answeredClient(t)...)
			floor, err := serveHistoricalMailFloor(ctx, row.cfg, row.edge, listener)
			require.NoError(t, err)
			require.Equal(t, row.answers, floor != nil)
			if floor != nil {
				t.Cleanup(func() { _ = floor.Unsubscribe() })
				require.NoError(t, listener.Conn.FlushWithContext(ctx))
			}

			dispatch := bustest.Client(t, url, answeredClient(t)...)
			streamID, err := dispatch.StreamID(ctx)
			require.NoError(t, err)
			answer, err := dispatch.RequestHistoricalMailboxFloor(ctx, bus.HistoricalMailFloorRequest{
				StreamID: streamID, SessionID: "ses_floor_start", Last: 1,
			})
			if !row.answers {
				require.ErrorIs(t, err, bus.ErrHistoricalMailFloorUnanswered)
				return
			}
			require.NoError(t, err)
			name, ok := bus.SessionConsumerName("ses_floor_start")
			require.True(t, ok)
			require.Equal(t, bus.HistoricalMailboxFloor{Source: "missing", Name: name}, answer)
		})
	}
}
