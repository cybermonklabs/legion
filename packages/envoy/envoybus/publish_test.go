//go:build unix

package envoybus_test

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func connectPublisher(t *testing.T, url, seed string) *envoybus.Publisher {
	t.Helper()
	publisher, err := envoybus.ConnectPublisher(t.Name(), []string{url}, testnats.SeedOnly(seed), natsgrant.DispatchPublisherReplyPrefix(dispatchIdentity), envoybus.PublisherClocks{})
	require.NoError(t, err)
	t.Cleanup(publisher.Close)
	return publisher
}

func publisherFixture(t *testing.T, subjects ...string) (*envoybus.Publisher, nats.JetStreamContext) {
	t.Helper()
	hub := testnats.StartGranted(t)
	admin := testnats.Connect(t, hub.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: subjects, Storage: nats.MemoryStorage, Duplicates: time.Hour})
	require.NoError(t, err)
	return connectPublisher(t, hub.AdminURL, ""), js
}

// The listener's send route refuses a copy of Dispatch's that leaves less than 8 KiB of the server's max
// payload free. A publisher that was never connected does not know that limit yet.
//
//nolint:paralleltest // It finds its own waiting publish among the goroutines of the process.
func TestAPublisherRefusesTheCopiesThatTheSendRouteRefuses(t *testing.T) {
	const limit, session, id = 65536, "ses_room", "room-id"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	send := listenerwire.DirectSend{MessageID: "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a", Attempt: 1}
	item := contracts.AgentSendEnvelope(session, "envelope-id", contracts.Message{Source: "dispatch", Text: "a long message"})
	item.Payload = "p"
	stored := nats.Header{nats.MsgIdHdr: {id}}
	direct := nats.Header{
		nats.MsgIdHdr: {id}, "Envoy-First-Handling": {epoch}, "Envoy-Direct-Send-Attempt": {"1"},
		"Envoy-Direct-Send-Message": {send.MessageID}, "Envoy-Direct-Send-Event": {item.EventID},
	}
	for _, operation := range []struct {
		name    string
		header  nats.Header
		publish func(context.Context, *envoybus.Publisher, listenerwire.Envelope) (envoybus.StoredAck, error)
	}{
		{"a stored copy", stored, func(ctx context.Context, p *envoybus.Publisher, sized listenerwire.Envelope) (envoybus.StoredAck, error) {
			return p.PublishStoredAck(ctx, item.Topic, sized, id)
		}},
		{"a direct Send", direct, func(ctx context.Context, p *envoybus.Publisher, sized listenerwire.Envelope) (envoybus.StoredAck, error) {
			return p.PublishDirectSend(ctx, item.Topic, sized, id, send, epoch)
		}},
	} {
		encoded, err := json.Marshal(item)
		require.NoError(t, err)
		room := limit - native.OriginHeaderRoomBytes - bus.MessageBytes(&nats.Msg{Header: operation.header}) - len(encoded)
		leaving := func(short int) listenerwire.Envelope {
			sized := item
			sized.Payload += strings.Repeat("p", room+short)
			return sized
		}
		for _, state := range []string{"connected", "before its first connection"} {
			t.Run(operation.name+"/"+state, func(t *testing.T) {
				server, url := testnats.StartConfig(t, "max_payload: "+strconv.Itoa(limit)+"\njetstream {}\n", []string{"-js"}, true)
				owner, err := bus.ConnectOwningStream([]string{url})
				require.NoError(t, err)
				owner.Close()
				if state != "connected" {
					server.Stop(t)
				}
				publisher := connectPublisher(t, url, "")
				answered := make(chan error, 1)
				go func() {
					_, err := operation.publish(testwait.Context(t), publisher, leaving(1))
					answered <- err
				}()
				if state != "connected" {
					testwait.Eventually(t, "the publish to wait for the first connection", func() bool {
						return len(goroutinetest.Running("ensureConnWithContext")) != 0
					})
					server.Start(t)
				}
				require.ErrorIs(t, testwait.Receive(t, "the publish of the larger copy", answered), envoybus.ErrTooLarge)
				require.Zero(t, server.StoredOn(t, testwait.Context(t), bus.Stream, item.Topic))
				ack, err := operation.publish(testwait.Context(t), publisher, leaving(0))
				require.NoError(t, err, "a copy that leaves exactly 8 KiB free")
				require.False(t, ack.Duplicate)
			})
		}
	}
}

func TestAStoredSendIsStoredOnceUnderItsId(t *testing.T) {
	t.Parallel()
	publisher, js := publisherFixture(t, "notifications.>")
	ctx := testwait.Context(t)
	item := contracts.AgentSendEnvelope("ses_stored", "envelope-id", contracts.Message{Source: "dispatch", Text: "first"})
	first, err := publisher.PublishStoredAck(ctx, item.Topic, item, "dispatch-owned-id")
	require.NoError(t, err)
	require.NotZero(t, first.Sequence)
	require.False(t, first.Duplicate)
	item.EventID = "another-envelope"
	repeat, err := publisher.PublishStoredAck(ctx, item.Topic, item, "dispatch-owned-id")
	require.NoError(t, err)
	require.Equal(t, first.Sequence, repeat.Sequence)
	require.True(t, repeat.Duplicate)
	for _, id := range []string{"", " dispatch-owned-id", "dispatch-owned-id\t", "dispatch-owned\nid", "dispatch-owned\rid"} {
		_, err = publisher.PublishStoredAck(ctx, item.Topic, item, id)
		require.ErrorIs(t, err, envoybus.ErrPublicationID, "%q", id)
		_, err = publisher.PublishDirectSend(ctx, item.Topic, item, id, listenerwire.DirectSend{}, "")
		require.ErrorIs(t, err, envoybus.ErrPublicationID, "%q", id)
	}
	info, err := js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, uint64(1), info.State.Msgs)
	stored, err := js.GetMsg(bus.Stream, first.Sequence)
	require.NoError(t, err)
	require.Equal(t, "dispatch-owned-id", stored.Header.Get(nats.MsgIdHdr))

	_, err = js.UpdateStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage, MaxBytes: int64(info.State.Bytes), Discard: nats.DiscardNew, Duplicates: time.Hour})
	require.NoError(t, err)
	_, err = publisher.PublishStoredAck(ctx, item.Topic, item, "stream-full-id")
	require.ErrorIs(t, err, envoybus.ErrStreamFull)
	require.NotErrorIs(t, err, envoybus.ErrUnacknowledged)

	t.Run("no acknowledgement", func(t *testing.T) {
		hub := testnats.StartGranted(t)
		admin := testnats.Connect(t, hub.AdminURL)
		acks, err := admin.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		_, err = acks.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
		require.NoError(t, err)
		link := testnats.StartProxy(t, hub.AdminURL)
		noAck := connectPublisher(t, link.URL(), "")
		held := link.WithholdPublishAck(bus.Stream, 1)
		defer held.Release()
		waiting, giveUp := context.WithCancel(ctx)
		defer giveUp()
		answered := make(chan error, 1)
		go func() {
			_, err := noAck.PublishStoredAck(waiting, item.Topic, item, "unacknowledged-id")
			answered <- err
		}()
		testwait.Receive(t, "the stored acknowledgement to be withheld", held.Held())
		giveUp()
		err = testwait.Receive(t, "the publish to end without its acknowledgement", answered)
		require.ErrorIs(t, err, envoybus.ErrUnacknowledged)
		require.NotErrorIs(t, err, envoybus.ErrPublishDenied)
		require.NotErrorIs(t, err, envoybus.ErrStreamFull)
	})

	t.Run("a refused right", func(t *testing.T) {
		seed, key := testnats.User(t)
		hub := testnats.StartGranted(t, testnats.GrantedUser{Public: key, Grant: testnats.Grant{
			Publish: testnats.GrantRules{Allow: []string{"$JS.API.>"}}, Subscribe: testnats.GrantRules{Allow: []string{natsgrant.DispatchPublisherReplyPrefix(dispatchIdentity) + ".>"}},
		}})
		admin := testnats.Connect(t, hub.AdminURL)
		granted, err := admin.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		_, err = granted.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
		require.NoError(t, err)
		refused := connectPublisher(t, hub.URL(), seed)
		_, err = refused.PublishStoredAck(ctx, item.Topic, item, "refused-id")
		require.ErrorIs(t, err, envoybus.ErrPublishDenied)
		require.NotErrorIs(t, err, envoybus.ErrStreamFull)
	})
}

// Another machine's listener may publish under nats.go's own inboxes, and it sees the reply address of a
// message on the notification lanes.
func TestAnAcknowledgementFromAnotherMachineCountsForNothing(t *testing.T) {
	t.Parallel()
	_, err := envoybus.ConnectPublisher(t.Name(), []string{"nats://127.0.0.1:1"}, testnats.SeedOnly(""), "", envoybus.PublisherClocks{})
	require.ErrorContains(t, err, "reply prefix")
	seed, public := testnats.User(t)
	host := natsgrant.ListenerHost("example-host", nil)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: host.Publish, Deny: host.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: host.Subscribe, Deny: host.SubscribeDeny},
	}})
	admin := testnats.Connect(t, hub.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	violations := make(chan error, 1)
	stranger, err := testnats.ConnectSeed(t, hub.URL(), seed, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { violations <- err }))
	require.NoError(t, err)
	t.Cleanup(stranger.Close)
	item := contracts.AgentSendEnvelope("ses_stored", "envelope-id", contracts.Message{Source: "dispatch", Text: "first"})
	heard := make(chan *nats.Msg, 1)
	_, err = stranger.Subscribe(item.Topic, func(m *nats.Msg) { heard <- m })
	require.NoError(t, err)
	require.NoError(t, stranger.FlushWithContext(testwait.Context(t)))
	link := testnats.StartProxy(t, hub.AdminURL)
	publisher := connectPublisher(t, link.URL(), "")
	held := link.WithholdPublishAck(bus.Stream, 1)
	defer held.Release()
	waiting, giveUp := context.WithCancel(testwait.Context(t))
	defer giveUp()
	answered := make(chan error, 1)
	go func() {
		_, err := publisher.PublishStoredAck(waiting, item.Topic, item, "acknowledged-by-nobody")
		answered <- err
	}()
	testwait.Receive(t, "the stream's acknowledgement to be withheld", held.Held())
	sent := testwait.Receive(t, "the message on the other machine", heard)
	require.NoError(t, stranger.Publish(sent.Reply, []byte(`{"stream":"`+bus.Stream+`","seq":1}`)))
	select {
	case err := <-answered:
		t.Fatalf("the publish ended with %v on the other machine's acknowledgement", err)
	case refused := <-violations:
		require.ErrorContains(t, refused, sent.Reply)
	}
	giveUp()
	require.ErrorIs(t, testwait.Receive(t, "the publish to end without its acknowledgement", answered), envoybus.ErrUnacknowledged)
}

func TestADirectSendCarriesItsProof(t *testing.T) {
	t.Parallel()
	publisher, js := publisherFixture(t, "notifications.>", "envoy.private.direct_send.>")
	ctx := testwait.Context(t)
	const session = "ses_proof"
	const message = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	for i, subject := range []string{"notifications.agent." + session, "notifications.dispatch.agent.PRIV." + session} {
		item := contracts.AgentSendEnvelope(session, subject, contracts.Message{Source: "dispatch", Text: "A person's Send."})
		send := listenerwire.DirectSend{MessageID: message, Attempt: i + 1}
		publicationID := bus.KeyedMsgID(item, item.Topic)
		ack, err := publisher.PublishDirectSend(ctx, subject, item, publicationID, send, epoch)
		require.NoError(t, err)
		stored, err := js.GetMsg(bus.Stream, ack.Sequence)
		require.NoError(t, err)
		require.Equal(t, subject, stored.Subject)
		require.Equal(t, epoch, stored.Header.Get("Envoy-First-Handling"))
		require.Equal(t, message, stored.Header.Get("Envoy-Direct-Send-Message"))
		require.Equal(t, strconv.Itoa(i+1), stored.Header.Get("Envoy-Direct-Send-Attempt"))
		require.Equal(t, item.EventID, stored.Header.Get("Envoy-Direct-Send-Event"))
		attempt, publication := bus.DirectSendOnFrame(session, "stream-1", bus.SessionMessage{Subject: stored.Subject, Header: stored.Header, StreamSeq: stored.Sequence})
		require.Equal(t, bus.DirectSendAttempt{Session: session, Message: message, Attempt: i + 1}, attempt)
		require.Equal(t, epoch, publication.Epoch)
		publicAttempt := envoybus.DirectSendAttempt{Session: session, Message: message, Attempt: i + 1}
		publicPublication := envoybus.DirectSendPublication{StreamID: "stream-1", EventID: item.EventID, Epoch: epoch}
		require.NoError(t, publisher.RecordDirectSendOrigin(ctx, publicAttempt, publicPublication, ack))
		origin := "envoy.private.direct_send.origin." + session + "." + message + "." + stored.Header.Get("Envoy-Direct-Send-Attempt")
		record, err := js.GetLastMsg(bus.Stream, origin)
		require.NoError(t, err)
		var proof bus.DirectSendPublication
		require.NoError(t, json.Unmarshal(record.Data, &proof))
		require.Equal(t, publication, proof)
		repeat, err := publisher.PublishDirectSend(ctx, subject, item, publicationID, send, epoch)
		require.NoError(t, err)
		require.True(t, repeat.Duplicate)
		publicAttempt.Attempt += 10
		require.NoError(t, publisher.RecordDirectSendOrigin(ctx, publicAttempt, publicPublication, repeat))
		_, err = js.GetLastMsg(bus.Stream, "envoy.private.direct_send.origin."+session+"."+message+"."+strconv.Itoa(publicAttempt.Attempt))
		require.ErrorIs(t, err, nats.ErrMsgNotFound)
	}
	item := contracts.AgentSendEnvelope(session, "rolling-send", contracts.Message{Source: "dispatch", Text: "one message across a release"})
	publicationID := bus.KeyedMsgID(item, item.Topic)
	old, err := publisher.PublishDirectSend(ctx, item.Topic, item, publicationID, listenerwire.DirectSend{MessageID: message, Attempt: 30}, epoch)
	require.NoError(t, err)
	renewed, err := publisher.PublishDirectSend(ctx, "notifications.dispatch.agent.PRIV."+session, item, publicationID, listenerwire.DirectSend{MessageID: message, Attempt: 31}, epoch)
	require.NoError(t, err)
	require.True(t, renewed.Duplicate)
	require.Equal(t, old.Sequence, renewed.Sequence)
}
