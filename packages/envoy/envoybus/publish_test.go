package envoybus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestStoredPublisherRequiresAnIDBeforeSending(t *testing.T) {
	t.Parallel()
	const prefix = "_INBOX_envoy.dispatch.host%2Eexample"
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{prefix + ".>"}},
	}})
	admin := testnats.Connect(t, hub.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	publisher, err := ConnectPublisher(t.Name(), []string{hub.URL()}, testnats.SeedOnly(seed), prefix, PublisherClocks{})
	require.NoError(t, err)
	defer publisher.Close()
	testwait.Eventually(t, "the publisher connection", publisher.Connected)
	item := listenerwire.Envelope{Topic: "notifications.agent.receiver", EventID: "dispatch-71", DedupeKey: "dispatch-71", Source: "dispatch"}
	window := publisher.WindowUntil(nil)
	require.ErrorIs(t, <-window.PublishStoredAsync(item.Topic, item, ""), ErrNoPublicationID)
	_, err = publisher.PublishStoredAck(testwait.Context(t), item.Topic, item, "")
	require.ErrorIs(t, err, ErrNoPublicationID)
	require.ErrorIs(t, <-window.PublishAsync(listenerwire.Envelope{Topic: item.Topic}), ErrNoPublicationID)
	require.ErrorIs(t, <-window.ForwardToSession("receiver", item, ForwardOptions{}), ErrNoPublicationID)
	info, err := js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Zero(t, info.State.Msgs)
	const id = "dispatch-71:notifications.agent.receiver"
	require.NoError(t, <-window.PublishStoredAsync(item.Topic, item, id))
	require.NoError(t, <-publisher.WindowUntil(nil).PublishStoredAsync(item.Topic, item, id))
	info, err = js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.EqualValues(t, 1, info.State.Msgs)
	stored, err := js.GetLastMsg(bus.Stream, item.Topic)
	require.NoError(t, err)
	require.Equal(t, id, stored.Header.Get(nats.MsgIdHdr))
	past := func() time.Time { return time.Unix(0, 0) }
	require.ErrorIs(t, <-publisher.WindowUntil(past).PublishStoredAsync(item.Topic, item, id), ErrWindowDeadline)
}
