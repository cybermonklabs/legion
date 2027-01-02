//go:build testhooks

package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type sizeAcknowledgementClock struct{ begin func() }

func (c sizeAcknowledgementClock) WithTimeout(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	c.begin()
	return context.WithCancel(parent)
}

func TestASessionCopyLeavesRoomWhenItsConnectionLearnsASmallerLimit(t *testing.T) {
	t.Parallel()
	const subject, msgID, smaller = "notifications.agent.ses_falling_room", "falling-room", 16384
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	enrolled := listenerwire.DirectSend{MessageID: "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a", Attempt: 1}
	direct := msgIDHeader(msgID)
	direct.Set(FirstHandlingHeader, epoch)
	direct.Set(directSendAttemptHeader, "1")
	direct.Set(directSendMessageHeader, enrolled.MessageID)
	direct.Set(directSendEventHeader, sizeEnvelope(subject, "").EventID)
	type send = func(context.Context, *Client, contracts.Envelope) error
	sessionCopy := send(func(ctx context.Context, c *Client, item contracts.Envelope) error {
		_, err := c.PublishSessionCopy(ctx, subject, item, msgID)
		return err
	})
	for _, row := range []struct {
		name       string
		background bool
		header     nats.Header
		send       send
	}{
		{"background=false", false, msgIDHeader(msgID), sessionCopy},
		{"background=true", true, msgIDHeader(msgID), sessionCopy},
		{"a first copy of Dispatch's", false, msgIDHeader(msgID), func(ctx context.Context, c *Client, item contracts.Envelope) error {
			_, err := c.PublishFirstCopy(ctx, subject, item, msgID)
			return err
		}},
		{"a direct message that records its first handling", false, direct, func(ctx context.Context, c *Client, item contracts.Envelope) error {
			_, err := c.PublishEnrolledDirectSend(ctx, subject, item, msgID, enrolled, epoch)
			return err
		}},
	} {
		background := row.background
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			config := "max_payload: 65536\njetstream {}\n"
			if background {
				config = "max_payload: 16384\njetstream {}\n"
			}
			server, uri := testnats.StartConfig(t, config, []string{"-js"}, true)
			owner, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatal(err)
			}
			owner.Close()
			reached := make(chan struct{})
			options := []ConnectOption{WithReconnectWait(10 * time.Millisecond), WithPublishAcknowledgementClock(clocktest.New(time.Now()))}
			if background {
				server.Stop(t)
				options = append(options, WithConnectInBackground(),
					WithPublishAcknowledgementClock(sizeAcknowledgementClock{begin: sync.OnceFunc(func() { close(reached) })}))
			}
			client, err := Connect([]string{uri}, options...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			if background {
				if limit := client.payloadLimit(); limit != 0 {
					t.Fatalf("unconnected client knows limit %d", limit)
				}
			} else {
				client.beforeStoredSend = func(bool) {
					server.Restart(t, "max_payload: 16384\njetstream {}\n")
					testwait.Until(t, "the smaller payload limit after reconnect", func() (int64, bool) {
						limit := client.Connection().MaxPayload()
						return limit, client.Connected() && limit == smaller
					})
				}
			}
<<<<<<< HEAD
			header := MessageBytes(&nats.Msg{Header: msgIDHeader(msgID)})
			item := forwardSizeEnvelope(subject, sizedPayloadOf(t, forwardSizeEnvelope, subject, smaller-native.OriginHeaderRoomBytes-header+1))
=======
			room := smaller - native.OriginHeaderRoomBytes - MessageBytes(&nats.Msg{Header: row.header})
			item := sizeEnvelope(subject, sizedPayload(t, subject, room+1))
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
			result := make(chan error, 1)
			go func() { result <- row.send(testnats.Context(t), client, item) }()
			if background {
				testwait.Receive(t, "the publish waiting for its first connection", reached)
				server.Start(t)
			}
			err = testwait.Receive(t, "the publish against the smaller limit", result)
			var large *MessageTooLargeError
			if !errors.As(err, &large) || large.Room != native.OriginHeaderRoomBytes || large.MaxPayload != smaller {
				t.Fatalf("publish returned %v, want size refusal leaving 8 KiB under %d", err, smaller)
			}
			if got := server.StoredOn(t, testnats.Context(t), Stream, subject); got != 0 {
				t.Fatalf("stored %d copies that leave too little room", got)
			}
		})
	}
}
