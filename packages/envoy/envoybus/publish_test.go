//go:build unix

package envoybus_test

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func publisherFixture(t *testing.T, subjects ...string) (*envoybus.Publisher, nats.JetStreamContext) {
	t.Helper()
	hub := testnats.StartGranted(t)
	admin := testnats.Connect(t, hub.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: subjects, Storage: nats.MemoryStorage, Duplicates: time.Hour})
	require.NoError(t, err)
	publisher, err := envoybus.ConnectPublisher(t.Name(), []string{hub.AdminURL}, testnats.SeedOnly(""), "", envoybus.PublisherClocks{})
	require.NoError(t, err)
	t.Cleanup(publisher.Close)
	return publisher, js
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
	_, err = publisher.PublishStoredAck(ctx, item.Topic, item, "")
	require.ErrorIs(t, err, envoybus.ErrNoPublicationID)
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
		noAck, err := envoybus.ConnectPublisher(t.Name(), []string{link.URL()}, testnats.SeedOnly(""), "", envoybus.PublisherClocks{})
		require.NoError(t, err)
		t.Cleanup(noAck.Close)
		held := link.WithholdPublishAck(bus.Stream, 1)
		defer held.Release()
		limit, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
		defer cancel()
		_, err = noAck.PublishStoredAck(limit, item.Topic, item, "unacknowledged-id")
		require.ErrorIs(t, err, envoybus.ErrUnacknowledged)
		require.NotErrorIs(t, err, envoybus.ErrPublishDenied)
		require.NotErrorIs(t, err, envoybus.ErrStreamFull)
		testwait.Receive(t, "the stored acknowledgement to be withheld", held.Held())
	})

	t.Run("a refused right", func(t *testing.T) {
		seed, key := testnats.User(t)
		hub := testnats.StartGranted(t, testnats.GrantedUser{Public: key, Grant: testnats.Grant{
			Publish: testnats.GrantRules{Allow: []string{"$JS.API.>"}}, Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>"}},
		}})
		admin := testnats.Connect(t, hub.AdminURL)
		granted, err := admin.JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		_, err = granted.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
		require.NoError(t, err)
		refused, err := envoybus.ConnectPublisher(t.Name(), []string{hub.URL()}, testnats.SeedOnly(seed), "", envoybus.PublisherClocks{})
		require.NoError(t, err)
		t.Cleanup(refused.Close)
		_, err = refused.PublishStoredAck(ctx, item.Topic, item, "refused-id")
		require.ErrorIs(t, err, envoybus.ErrPublishDenied)
		require.NotErrorIs(t, err, envoybus.ErrStreamFull)
	})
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
		ack, err := publisher.PublishDirectSend(ctx, subject, item, "publication-"+subject, send, epoch)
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
		repeat, err := publisher.PublishDirectSend(ctx, subject, item, "publication-"+subject, send, epoch)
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
	copy, err := publisher.PublishDirectSend(ctx, "notifications.dispatch.agent.PRIV."+session, item, publicationID, listenerwire.DirectSend{MessageID: message, Attempt: 31}, epoch)
	require.NoError(t, err)
	require.True(t, copy.Duplicate)
	require.Equal(t, old.Sequence, copy.Sequence)
}
