package bus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func TestANotificationPullSaysSoWhenItSentNothing(t *testing.T) {
	t.Parallel()
	client := ciPullClient(t, false)
	conn := client.ConnectedConn()
	requests, err := conn.SubscribeSync("$JS.API.CONSUMER.>")
	if err != nil {
		t.Fatal(err)
	}
	config := jetstream.ConsumerConfig{
		Name: "ci-wait-unsent", FilterSubject: ciPullTestSubject, DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy: jetstream.AckNonePolicy, MemoryStorage: true, InactiveThreshold: time.Minute,
	}
	ended, cancel := context.WithCancel(rowWait(t))
	cancel()
	if _, err := client.CreateNotificationPull(ended, config); !errors.Is(err, ErrUnsent) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a create under a cancelled context = %v, want ErrUnsent and context.Canceled", err)
	}
	pull, err := client.CreateNotificationPull(rowWait(t), config)
	if err != nil {
		t.Fatalf("create the notification consumer: %v", err)
	}
	if err := pull.CheckInfo(ended); !errors.Is(err, ErrUnsent) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a read of the consumer under a cancelled context = %v, want ErrUnsent and context.Canceled", err)
	}
	if _, err := pull.Next(ended, time.Second); !errors.Is(err, ErrUnsent) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a pull under a cancelled context = %v, want ErrUnsent and context.Canceled", err)
	}
	if err := conn.FlushWithContext(rowWait(t)); err != nil {
		t.Fatal(err)
	}
	pending, _, err := requests.Pending()
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	for range pending {
		msg, err := requests.NextMsg(time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(strings.Split(msg.Subject, "."), config.Name) {
			sent = append(sent, msg.Subject)
		}
	}
	if want := "$JS.API.CONSUMER.CREATE." + Stream + "." + config.Name + "." + ciPullTestSubject; !slices.Equal(sent, []string{want}) {
		t.Fatalf("the calls sent the requests %q for the consumer, want only the create under a standing context, %q", sent, want)
	}
	if err := client.DeleteNotificationConsumer(rowWait(t), config.Name); err != nil {
		t.Fatalf("delete the notification consumer: %v", err)
	}
	client.Close()
	if _, err := client.CreateNotificationPull(rowWait(t), config); !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("a create on a closed client = %v, want ErrUnsent and ErrRequestLostWithConnection", err)
	}
}
