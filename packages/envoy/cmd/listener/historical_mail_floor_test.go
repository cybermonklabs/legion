package main

import (
	"bufio"
	"context"
	"encoding/json"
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

// The floor-only process of the way back runs under exactly the cluster listener's grant. At its
// start it reads, once, the floor of each mailbox that holds a copy in Dispatch's custody, prints
// how many copies it read and which mailboxes it could not read, and only then prints ready. It
// answers Dispatch's request from that snapshot, marked as the floor-only process's, also after the
// mailbox's consumer acknowledged more; a mailbox it could not read is refused, and a mailbox outside
// the snapshot is answered as unsnapshotted. It moves no consumer. Without the grant's floor
// subscription it never prints ready and exits 1.
func TestTheFloorOnlyProcessAnswersFromItsSnapshotUnderTheListenerGrant(t *testing.T) {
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
			const machine, session, unreadable, outside = "floor-only", "ses_floor_only_mailbox", "ses_floor_only_unreadable", "ses_floor_only_outside"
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
			_, err = js.CreateStream(ctx, jetstream.StreamConfig{
				Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
				Retention: jetstream.LimitsPolicy, Metadata: map[string]string{bus.StreamIDMetadataKey: "floor-only-fixture"},
			})
			require.NoError(t, err)
			name, ok := bus.SessionConsumerName(session)
			require.True(t, ok)
			mailbox, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
				Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: contracts.LegacyAgentSubject(session),
			})
			require.NoError(t, err)
			unreadableName, ok := bus.SessionConsumerName(unreadable)
			require.True(t, ok)
			_, err = js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
				Durable: unreadableName, AckPolicy: jetstream.AckExplicitPolicy, DeliverPolicy: jetstream.DeliverNewPolicy,
				FilterSubject: contracts.LegacyAgentSubject(unreadable),
			})
			require.NoError(t, err)
			var held []bus.ControllerHistoricalMailListRow
			for _, recipient := range []string{session, session, unreadable} {
				ack, err := js.Publish(ctx, contracts.LegacyAgentSubject(recipient), []byte(`{"source":"agent"}`))
				require.NoError(t, err)
				held = append(held, bus.ControllerHistoricalMailListRow{Sequence: ack.Sequence, Subject: contracts.LegacyAgentSubject(recipient), Quarantined: true})
			}
			page, err := json.Marshal(bus.ControllerHistoricalMailListAnswer{Rows: held, Total: uint64(len(held))})
			require.NoError(t, err)
			listed, err := admin.ServeControllerDelivery(ctx, func(_ context.Context, operation string, _ []byte) bus.ControllerDeliveryAnswer {
				if operation != bus.ControllerHistoricalMailListOperation {
					return bus.ControllerDeliveryAnswer{Error: "unexpected operation " + operation}
				}
				return bus.ControllerDeliveryAnswer{Value: page}
			})
			require.NoError(t, err)
			t.Cleanup(func() { _ = listed.Unsubscribe() })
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
			summary := testwait.Receive(t, "the floor-only process's snapshot line", lines)
			require.Equal(t, "historical mailbox floor snapshot: 3 held copies in 2 mailboxes; 1 held copies in 1 mailboxes could not be read and stay UNKNOWN: ["+unreadable+"]", summary)
			if row.drops != "" {
				require.Equal(t, 1, testwait.Receive(t, "the floor-only process's exit without its floor subscription", exited))
				for line := range lines {
					require.NotEqual(t, historicalMailFloorReady, line, "the floor-only process printed ready without its floor subscription")
				}
				return
			}
			require.Equal(t, historicalMailFloorReady, testwait.Receive(t, "the floor-only process's ready line", lines))

			second, err := mailbox.Next(jetstream.FetchMaxWait(testwait.UntilGiveUp(t)))
			require.NoError(t, err)
			require.NoError(t, second.DoubleAck(ctx))
			acked, err := mailbox.Info(ctx)
			require.NoError(t, err)
			require.Greater(t, acked.AckFloor.Stream, before.AckFloor.Stream, "the control must move the live ack floor")

			dispatch := bustest.Client(t, server.URL(), answeredClient(t, bus.WithEnvironment(testnats.SeedOnly(dispatchSeed)))...)
			streamID, err := dispatch.StreamID(ctx)
			require.NoError(t, err)
			last := held[len(held)-1].Sequence
			floor, err := dispatch.RequestHistoricalMailboxFloor(ctx, bus.HistoricalMailFloorRequest{StreamID: streamID, SessionID: session, Last: last})
			require.NoError(t, err)
			require.Equal(t, "consumer", floor.Source)
			require.Equal(t, bus.HistoricalMailFloorSnapshotResponder, floor.Responder)
			require.Equal(t, before.AckFloor.Stream, floor.AckFloor, "the floor-only process must answer the ack floor of its snapshot, not the live one")
			_, err = dispatch.RequestHistoricalMailboxFloor(ctx, bus.HistoricalMailFloorRequest{StreamID: streamID, SessionID: unreadable, Last: last})
			require.ErrorIs(t, err, bus.ErrHistoricalMailFloorRefused)
			require.ErrorContains(t, err, "could not read mailbox "+unreadable)
			outsideFloor, err := dispatch.RequestHistoricalMailboxFloor(ctx, bus.HistoricalMailFloorRequest{StreamID: streamID, SessionID: outside, Last: last})
			require.NoError(t, err)
			require.Equal(t, "unsnapshotted", outsideFloor.Source)
			require.Equal(t, bus.HistoricalMailFloorSnapshotResponder, outsideFloor.Responder)
			after, err := mailbox.Info(ctx)
			require.NoError(t, err)
			require.Equal(t, acked.AckFloor, after.AckFloor, "the floor-only process moved the ack floor")
			require.Equal(t, acked.Delivered, after.Delivered, "the floor-only process moved the delivered sequence")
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
			admin := testnats.Connect(t, url)
			t.Cleanup(admin.Close)
			js, err := jetstream.New(admin)
			require.NoError(t, err)
			_, err = js.CreateStream(ctx, jetstream.StreamConfig{
				Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: jetstream.FileStorage,
				Retention: jetstream.LimitsPolicy, Metadata: map[string]string{bus.StreamIDMetadataKey: "historical-mail-floor-fixture"},
			})
			require.NoError(t, err)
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
