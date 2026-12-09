package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A size refusal belongs to the physical publish, not to its caller's remaining time. A diagnostic
// cache left too small or too large must not decide whether an envelope fits, under a live,
// cancelled or expired context. The server's actual limit and every consumer-visible result stay
// real; only the diagnostic snapshot is set to the stale values.
func TestEnvelopePayloadRefusalUsesThePhysicalLimitBeforeCancellation(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	limit := conn.MaxPayload()
	if limit <= 0 {
		t.Fatalf("advertised payload limit = %d, want a positive limit", limit)
	}
	// Keep a delayed initial callback from refreshing a row's diagnostic snapshot. No connection
	// event is needed by these publishes on an already-connected transport.
	client.connFlagMu.Lock()
	defer client.connFlagMu.Unlock()
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	received, err := observer.SubscribeSync("notifications.>")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := observer.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	transports := []struct {
		name, topic, subject    string
		stored, explicit, msgID bool
	}{
		{
			name: "automatic-stored", topic: "notifications.team.physical-payload", subject: "notifications.team.physical-payload",
			stored: true, msgID: true,
		},
		{
			name: "explicit-stored", topic: contracts.RoleTopicPrefix + "physical-payload", subject: contracts.LegacyAgentSubject("ses_physical_payload"),
			stored: true, explicit: true, msgID: true,
		},
		{
			name: "stored-without-id", topic: contracts.RoleTopicPrefix + "physical-payload", subject: contracts.LegacyAgentSubject("ses_payload_without_id"),
			stored: true, explicit: true,
		},
		{
			name: "core", topic: "notifications.lxspec.physical-payload", subject: "notifications.lxspec.physical-payload",
		},
	}

	var stored uint64
	for _, change := range []struct {
		name  string
		limit int64
	}{
		{"diagnostic-too-small", limit / 2},
		{"diagnostic-too-large", limit * 2},
	} {
		client.maxPayload.Store(change.limit)
		for _, transport := range transports {
			if got := client.UsesCoreTransport(transport.subject); got == transport.stored {
				t.Fatalf("UsesCoreTransport(%q) = %t, want %t", transport.subject, got, !transport.stored)
			}
			for _, state := range []string{"live", "cancelled", "expired"} {
				for _, size := range []string{"at-limit", "data-over-limit", "headers-over-limit"} {
					if size == "headers-over-limit" && !transport.msgID {
						continue
					}
					t.Run(change.name+"/"+transport.name+"/"+state+"/"+size, func(t *testing.T) {
						key := change.name + "." + transport.name + "." + state + "." + size
						item := contracts.Envelope{
							EventID: key, Source: "github", SourceEventID: key,
							Topic: transport.topic, DedupeKey: "github." + key,
							IssuedAt: 1, PayloadSummary: "physical payload", TraceID: key,
						}
						msgID := ""
						headerBytes := 0
						if transport.msgID {
							msgID = ForwardMsgID(item.DedupeKey, transport.subject)
							header := nats.Msg{Header: nats.Header{nats.MsgIdHdr: []string{msgID}}}
							headerBytes = header.Size()
						}
						dataSize := int(limit) - headerBytes
						switch size {
						case "data-over-limit":
							dataSize = int(limit) + 1
						case "headers-over-limit":
							dataSize++
							if headerBytes <= 0 || int64(dataSize) > limit {
								t.Fatalf("header-only overflow has data %d and headers %d against %d", dataSize, headerBytes, limit)
							}
						}
						data := sizeEnvelopeJSON(t, &item, dataSize)
						ctx, cancel := context.WithCancel(testwait.Context(t))
						var ended error
						switch state {
						case "cancelled":
							cancel()
							ended = context.Canceled
						case "expired":
							cancel()
							ctx, cancel = context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
							ended = context.DeadlineExceeded
						}
						defer cancel()
						var ack StoredAck
						if transport.explicit {
							ack, err = client.PublishStoredAck(ctx, transport.subject, item, msgID)
						} else {
							ack, err = client.PublishAckWithin(ctx, item)
						}
						sent := size == "at-limit" && ended == nil
						switch {
						case size != "at-limit":
							if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
								t.Fatalf("publish = %v, want ErrTooLarge and ErrRefused", err)
							}
							if ended != nil && errors.Is(err, ended) {
								t.Fatalf("size refusal wraps %v, want the size verdict alone: %v", ended, err)
							}
						case ended != nil:
							if !errors.Is(err, ended) || errors.Is(err, ErrRefused) {
								t.Fatalf("fitting publish = %v, want %v without a size refusal", err, ended)
							}
							if !transport.stored && !errors.Is(err, ErrWindowEndedBeforePublish) {
								t.Fatalf("fitting core publish = %v, want ErrWindowEndedBeforePublish", err)
							}
						case err != nil:
							t.Fatalf("publish exactly at the physical limit: %v", err)
						}
						if errors.Is(err, ErrUnacknowledged) {
							t.Fatalf("publish = %v, but no unanswered send was made", err)
						}
						if !sent && ack != (StoredAck{}) {
							t.Fatalf("refused publish acknowledged %+v, want no acknowledgement", ack)
						}

						// A later marker on the same connection orders every attempted send before
						// the read. No quiet period stands in for evidence that nothing was sent.
						marker := []byte("marker:" + key)
						if transport.stored {
							if sent {
								stored++
								if ack.Sequence != stored || ack.Duplicate || ack.Resent {
									t.Fatalf("fitting publish acknowledgement = %+v, want new sequence %d", ack, stored)
								}
							}
							markerAck, err := client.JS().Publish(transport.subject, marker, nats.Context(testwait.Context(t)))
							if err != nil {
								t.Fatalf("store the ordered marker: %v", err)
							}
							stored++
							if markerAck.Sequence != stored {
								t.Fatalf("marker stored at %d, want %d; a refused publish reached the stream", markerAck.Sequence, stored)
							}
						} else {
							if err := conn.Publish(transport.subject, marker); err != nil {
								t.Fatalf("publish the ordered marker: %v", err)
							}
							if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
								t.Fatalf("flush the ordered marker: %v", err)
							}
						}
						if sent {
							message, err := received.NextMsgWithContext(testwait.Context(t))
							if err != nil {
								t.Fatalf("receive the fitting publish: %v", err)
							}
							if message.Subject != transport.subject || !bytes.Equal(message.Data, data) || message.Header.Get(nats.MsgIdHdr) != msgID {
								t.Fatalf("fitting publish changed its subject, envelope or message id: subject %q, data %d bytes, message id %q", message.Subject, len(message.Data), message.Header.Get(nats.MsgIdHdr))
							}
						}
						message, err := received.NextMsgWithContext(testwait.Context(t))
						if err != nil {
							t.Fatalf("receive the ordered marker: %v", err)
						}
						if message.Subject != transport.subject || !bytes.Equal(message.Data, marker) {
							t.Fatalf("received %d bytes on %s before the marker; a refused publish was sent", len(message.Data), message.Subject)
						}
					})
				}
			}
		}
	}
	info, err := client.JS().StreamInfo(Stream, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream after every marker: %v", err)
	}
	if info.State.Msgs != stored {
		t.Fatalf("stream holds %d messages, want the %d acknowledged envelopes and markers", info.State.Msgs, stored)
	}
}

// sizeEnvelopeJSON fills only an ASCII payload, so the requested JSON length is exact and does
// not depend on escaping. It measures with a one-byte payload, so the payload field's own JSON
// key and quotes are counted. The production publish still serializes the envelope itself.
func sizeEnvelopeJSON(t *testing.T, item *contracts.Envelope, size int) []byte {
	t.Helper()
	item.Payload = "p"
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal the envelope before padding: %v", err)
	}
	if len(data) > size {
		t.Fatalf("envelope with a one-byte payload has %d bytes, past the requested %d", len(data), size)
	}
	item.Payload = strings.Repeat("p", size-len(data)+1)
	data, err = json.Marshal(item)
	if err != nil || len(data) != size {
		t.Fatalf("padded envelope has %d bytes, want %d: %v", len(data), size, err)
	}
	return data
}

// Only an answered read of the connection's advertised limit refuses an envelope
// (checkEnvelopePayload). While a write holds nats.go's connection lock, that read under an ended
// ctx gives up at its floor (readWithin), and the check refuses nothing, leaving the send's own
// error to the caller. The row calls the check itself: a publish first reads the connection's
// status within the same ctx (ensureConnWithContext), and a held lock ends that read as a
// reconnect wait before the check runs. The control: once the lock is free, the same envelope
// under the same ended ctx is refused as too large.
func TestAnUnansweredEnvelopeLimitReadRefusesNothing(t *testing.T) {
	// Not parallel: the held check has a wall-clock bound, heldBound and heldMargin.
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	conn := testnats.Connect(t, hold.URL())
	t.Cleanup(conn.Close)
	limit := conn.MaxPayload()
	msg := &nats.Msg{Subject: "notifications.team.unanswered-payload-limit", Data: make([]byte, limit+1)}
	past, cancel := context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
	defer cancel()
	release := hold.HoldWriteLockUnfrozen(t, conn)
	held := testnats.AnswersWithin(t, heldBound+heldMargin, "the payload check under a held lock", func() error {
		return checkEnvelopePayload(past, conn, msg)
	})[0]
	testnats.RequireLockHeld(t, conn)
	release()
	if held != nil {
		t.Fatalf("payload check without an answered limit read = %v, want no refusal", held)
	}
	if err := checkEnvelopePayload(past, conn, msg); !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
		t.Fatalf("control: payload check once the lock is free = %v, want ErrTooLarge", err)
	}
}

// nats.go marks a reconnected connection connected before its callback goroutine reports the
// reconnect, and that report waits behind every callback queued before it. Until it runs, the
// connected flag the client's events keep (ConnectedConn) reads down. An oversized stored publish
// whose ctx has ended is refused as too large on that connection (ErrTooLarge, which the listener
// answers 413), not answered with the ended ctx's error (503): the size check reads the connection
// the publish connected over. A disconnect hook holds nats.go's callbacks once the drop's report
// has cleared the flag, so the reconnect's report waits; every step waits for an event.
//
// The controls: nats.go reads the connection connected, with the reconnect counted, while the flag
// reads down; a fitting envelope under the same ended ctx answers that ctx's error without a
// refusal; and once the hook lets go, a marker is the stream's first message, so neither publish
// was stored.
func TestAnOversizedStoredPublishIsRefusedWhileTheConnectedFlagLags(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, answered(t)...)
	conn := client.Connection()
	limit := conn.MaxPayload()
	before := conn.Stats().Reconnects
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	// Runs before the client closes, whose close is reported on the callback goroutine the hook holds.
	t.Cleanup(open)
	client.AddDisconnectHook(func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	})
	hold.Cut()
	hold.Restore()
	testwait.Receive(t, "control: the disconnect hook to hold nats.go's callbacks once the drop was reported", entered)
	waitForReconnect(t, conn, before)
	if client.Connected() {
		t.Fatal("control: the connected flag read up while the disconnect hook held the reconnect's report")
	}

	const topic = "notifications.team.connected-flag-lags"
	envelope := func(key, payload string) contracts.Envelope {
		return contracts.Envelope{
			EventID: key, Source: "github", SourceEventID: key,
			Topic: topic, DedupeKey: "github." + key, IssuedAt: 1, Payload: payload,
		}
	}
	past, cancel := context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
	defer cancel()
	ack, err := client.PublishAckWithin(past, envelope("oversized", strings.Repeat("p", int(limit)+1)))
	if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrUnacknowledged) || ack != (StoredAck{}) {
		t.Errorf("oversized publish under an ended ctx while the flag lags = %+v, %v; want ErrTooLarge alone", ack, err)
	}
	ack, err = client.PublishAckWithin(past, envelope("fitting", "fits"))
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRefused) || errors.Is(err, ErrUnacknowledged) || ack != (StoredAck{}) {
		t.Errorf("control: fitting publish under the same ended ctx = %+v, %v; want its deadline without a refusal", ack, err)
	}
	if client.Connected() {
		t.Fatal("control: the connected flag read up before the disconnect hook let go, so the publishes did not meet a lagging flag")
	}

	open()
	marker, err := client.JS().Publish(topic, []byte("marker"), nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the ordered marker: %v", err)
	}
	if marker.Sequence != 1 {
		t.Fatalf("marker stored at %d, want the stream's first message; a publish under the ended ctx was stored", marker.Sequence)
	}
}

// NATS counts every encoded header against the server's max payload: the keep headers a keep path
// writes (Keep.header) as much as the Nats-Msg-Id. On each keep path, the explicit subject's
// (PublishStoredAckKeptFor) and the envelope's own topic's (PublishAckWithinKeptFor), an envelope
// that fits with its Nats-Msg-Id alone and not with the keep headers beside it is refused
// ErrTooLarge, naming the bytes NATS counts, before anything is sent: under a live ctx, and under
// an ended one, where the send would answer only the ctx's error.
//
// The control: the same envelope on the same path with no keep fits. Under a live ctx it is stored
// with its Nats-Msg-Id and no keep header, and under an ended ctx it answers that ctx's error
// without a refusal.
func TestAnEnvelopeTheKeepHeadersTakePastTheMaxPayloadIsRefusedBeforeTheSend(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	limit := client.Connection().MaxPayload()
	if limit <= 0 {
		t.Fatalf("advertised payload limit = %d, want a positive limit", limit)
	}
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	received, err := observer.SubscribeSync("notifications.>")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := observer.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	const role = "keep-header-payload"
	keptSubject := KeptRoleForSubject(3*time.Hour, role)
	const ownTopic = "notifications.team.keep-header-payload"
	paths := []struct {
		name, topic, subject string
		publish              func(ctx context.Context, item contracts.Envelope, msgID string, keep Keep) (StoredAck, error)
	}{
		{
			name: "kept-copy", topic: contracts.RoleTopicPrefix + role, subject: keptSubject,
			publish: func(ctx context.Context, item contracts.Envelope, msgID string, keep Keep) (StoredAck, error) {
				return client.PublishStoredAckKeptFor(ctx, keptSubject, item, msgID, keep)
			},
		},
		{
			// publishJetStream derives the envelope's Nats-Msg-Id itself, the one the row computes.
			name: "own-topic", topic: ownTopic, subject: ownTopic,
			publish: func(ctx context.Context, item contracts.Envelope, _ string, keep Keep) (StoredAck, error) {
				return client.PublishAckWithinKeptFor(ctx, item, keep)
			},
		},
	}
	var stored uint64
	for _, path := range paths {
		for _, state := range []string{"live", "cancelled", "expired"} {
			t.Run(path.name+"/"+state, func(t *testing.T) {
				key := "keep-header." + path.name + "." + state
				item := contracts.Envelope{
					EventID: key, Source: "github", SourceEventID: key,
					Topic: path.topic, DedupeKey: "github." + key,
					IssuedAt: 1, PayloadSummary: "keep header payload", TraceID: key,
				}
				msgID := ForwardMsgID(item.DedupeKey, path.subject)
				keep := KeepFor(3*time.Hour, item.DedupeKey)
				idOnly := (&nats.Msg{Header: nats.Header{nats.MsgIdHdr: {msgID}}}).Size()
				keptHeader := keep.header()
				keptHeader.Set(nats.MsgIdHdr, msgID)
				withKeep := (&nats.Msg{Header: keptHeader}).Size()
				data := sizeEnvelopeJSON(t, &item, int(limit)-idOnly)
				if int64(len(data)+withKeep) <= limit {
					t.Fatalf("control: the keep headers leave the envelope at %d bytes against %d", len(data)+withKeep, limit)
				}
				ctx, cancel := context.WithCancel(testwait.Context(t))
				var ended error
				switch state {
				case "cancelled":
					cancel()
					ended = context.Canceled
				case "expired":
					cancel()
					ctx, cancel = context.WithDeadline(testwait.Context(t), time.Unix(0, 0))
					ended = context.DeadlineExceeded
				}
				defer cancel()

				ack, err := path.publish(ctx, item, msgID, keep)
				if !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) || errors.Is(err, ErrUnacknowledged) ||
					(ended != nil && errors.Is(err, ended)) || ack != (StoredAck{}) {
					t.Fatalf("publish with the keep headers = %+v, %v; want ErrTooLarge alone", ack, err)
				}
				if want := fmt.Sprintf("an envelope of %d bytes against the server's max payload of %d bytes", len(data)+withKeep, limit); !strings.Contains(err.Error(), want) {
					t.Fatalf("size refusal = %v, want it to name %q, the data with every header", err, want)
				}

				ack, err = path.publish(ctx, item, msgID, Keep{})
				sent := ended == nil
				switch {
				case sent && err != nil:
					t.Fatalf("control: the same envelope with no keep, at the limit with its Nats-Msg-Id: %v", err)
				case !sent && (!errors.Is(err, ended) || errors.Is(err, ErrRefused) || errors.Is(err, ErrUnacknowledged) || ack != (StoredAck{})):
					t.Fatalf("control: the same envelope with no keep under the ended ctx = %+v, %v; want %v without a refusal", ack, err, ended)
				}
				if sent {
					stored++
					if ack.Sequence != stored || ack.Duplicate || ack.Resent {
						t.Fatalf("control acknowledgement = %+v, want new sequence %d", ack, stored)
					}
				}

				// A later marker on the same connection orders every attempted send before the read.
				marker := []byte("marker:" + key)
				markerAck, err := client.JS().Publish(path.subject, marker, nats.Context(testwait.Context(t)))
				if err != nil {
					t.Fatalf("store the ordered marker: %v", err)
				}
				stored++
				if markerAck.Sequence != stored {
					t.Fatalf("marker stored at %d, want %d; a refused publish reached the stream", markerAck.Sequence, stored)
				}
				if sent {
					message, err := received.NextMsgWithContext(testwait.Context(t))
					if err != nil {
						t.Fatalf("receive the control publish: %v", err)
					}
					if message.Subject != path.subject || !bytes.Equal(message.Data, data) ||
						message.Header.Get(nats.MsgIdHdr) != msgID || message.Header.Get(KeptKeepForHeader) != "" {
						t.Fatalf("control publish arrived on %q with %d bytes, message id %q and keep %q; want %q, %d bytes, %q and no keep",
							message.Subject, len(message.Data), message.Header.Get(nats.MsgIdHdr), message.Header.Get(KeptKeepForHeader),
							path.subject, len(data), msgID)
					}
				}
				message, err := received.NextMsgWithContext(testwait.Context(t))
				if err != nil {
					t.Fatalf("receive the ordered marker: %v", err)
				}
				if message.Subject != path.subject || !bytes.Equal(message.Data, marker) {
					t.Fatalf("received %d bytes on %s before the marker; a refused publish was sent", len(message.Data), message.Subject)
				}
			})
		}
	}
}
