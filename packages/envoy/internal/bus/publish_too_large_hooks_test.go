//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type sizeAcknowledgementClock struct{ begin func() }

func (c sizeAcknowledgementClock) WithTimeout(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	c.begin()
	return context.WithCancel(parent)
}

func TestASessionCopyLeavesRoomWhenItsConnectionLearnsASmallerLimit(t *testing.T) {
	t.Parallel()
	for _, background := range []bool{false, true} {
		t.Run(fmt.Sprintf("background=%t", background), func(t *testing.T) {
			t.Parallel()
			const subject, msgID, smaller = "notifications.agent.ses_falling_room", "falling-room", 16384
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
			header := MessageBytes(&nats.Msg{Header: msgIDHeader(msgID)})
			item := sizeEnvelope(subject, sizedPayload(t, subject, smaller-native.OriginHeaderRoomBytes-header+1))
			result := make(chan error, 1)
			go func() {
				_, err := client.PublishSessionCopy(testnats.Context(t), subject, item, msgID)
				result <- err
			}()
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
