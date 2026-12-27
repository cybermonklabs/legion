package envoybus

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryPublishedPushConsumerDropsForgedRepliesAndSettlesRealDeliveries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		open func(*Publisher) *PushConsumer
	}{
		{"delivery", (*Publisher).DeliveryConsumer},
		{"jobs", (*Publisher).JobConsumer},
		{"legion", (*Publisher).LegionStateConsumer},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			admin := testnats.Connect(t, url)
			js, err := admin.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			_, err = js.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
			require.NoError(t, err)
			publisher, err := ConnectCommand(t.Name(), []string{url}, noEnvironment, "_INBOX_envoy.dispatch.host%2Eexample")
			require.NoError(t, err)
			t.Cleanup(publisher.client.Close)
			consumer := row.open(publisher)
			inbox := consumer.NewInbox()
			require.True(t, strings.HasPrefix(inbox, "_INBOX_envoy.dispatch.host%2Eexample."), inbox)
			config := ConsumerConfig{DeliverSubject: inbox, FilterSubject: "notifications.proof." + row.name,
				AckPolicy: AckExplicitPolicy, MaxAckPending: 1}
			handled := make(chan string, 8)
			sub, err := consumer.Bind(config.FilterSubject, inbox, func(message *DurableMessage) {
				handled <- string(message.Data)
				require.NoError(t, message.Ack())
			})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, sub.Unsubscribe()) })
			_, err = consumer.Create(testwait.Context(t), config)
			require.NoError(t, err)
			notices, err := admin.SubscribeSync("notifications.notice.forged")
			require.NoError(t, err)
			require.NoError(t, admin.FlushWithContext(testwait.Context(t)))
			require.NoError(t, admin.PublishRequest(inbox, "notifications.notice.forged", []byte("forged")))
			for i := range 2 {
				payload := "real-" + strconv.Itoa(i)
				_, err = js.Publish(config.FilterSubject, []byte(payload))
				require.NoError(t, err)
				require.Equal(t, payload, testwait.Receive(t, "the genuine delivery", handled))
			}
			testwait.Eventually(t, "both genuine deliveries to settle", func() bool {
				info, err := consumer.Info(testwait.Context(t))
				return err == nil && info.AckFloor.Stream == 2 && info.NumAckPending == 0
			})
			pending, _, err := notices.Pending()
			require.NoError(t, err)
			require.Zero(t, pending, "the forged notice reply must never be answered")
			select {
			case extra := <-handled:
				t.Fatalf("a forged delivery reached the callback: %q", extra)
			default:
			}
			before, err := consumer.Info(testwait.Context(t))
			require.NoError(t, err)
			config.MaxAckPending = 2
			after, err := consumer.Update(testwait.Context(t), config)
			require.NoError(t, err)
			require.Equal(t, before.Created, after.Created)
			require.Equal(t, before.AckFloor, after.AckFloor)
			require.Equal(t, 2, after.Config.MaxAckPending)
			require.NoError(t, consumer.Delete(testwait.Context(t)))
			_, err = consumer.Info(testwait.Context(t))
			require.ErrorIs(t, err, nats.ErrConsumerNotFound)
		})
	}
}
