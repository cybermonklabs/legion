package intake

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func openIntake(t *testing.T, js jetstream.JetStream, pool *pgxpool.Pool, spec ConsumerSpec) *Consumers {
	t.Helper()
	consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return consumers
}

func wakeConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonWake)
}

func keptConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonKept)
}

func reportsConsumerName(project string) string {
	return consumernames.DaemonConsumerName(project, consumernames.DaemonReports)
}

func keptNoticeFilter(project string) string {
	return keptNoticePrefix + project + ".>"
}

func ownWakeNames(project string) []string {
	return []string{consumernames.DaemonConsumerName(project, consumernames.DaemonPrivateWake),
		consumernames.DaemonConsumerName(project, consumernames.DaemonProjectWake)}
}

func fixedNames(project string) []string {
	return append([]string{dispatchConsumerName(project), wakeConsumerName(project), keptConsumerName(project), reportsConsumerName(project)}, ownWakeNames(project)...)
}

func consumerNames(t testing.TB, stream jetstream.Stream) []string {
	t.Helper()
	var names []string
	lister := stream.ConsumerNames(context.Background())
	for name := range lister.Name() {
		names = append(names, name)
	}
	if err := lister.Err(); err != nil {
		t.Fatalf("list the consumers: %v", err)
	}
	slices.Sort(names)
	return names
}

type consumerCalls struct {
	conn     *nats.Conn
	received chan *nats.Msg
	mu       sync.Mutex
	creates  []string
}

func watchConsumerCalls(t testing.TB, conn *nats.Conn) *consumerCalls {
	t.Helper()
	calls := &consumerCalls{conn: conn, received: make(chan *nats.Msg, 1<<14)}
	sub, err := conn.ChanSubscribe("$JS.API.CONSUMER.>", calls.received)
	if err != nil {
		t.Fatalf("watch the consumer requests: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the spy's subscription: %v", err)
	}
	return calls
}

func (c *consumerCalls) created(t testing.TB) []string {
	t.Helper()
	if err := c.conn.Flush(); err != nil {
		t.Fatalf("flush the spy: %v", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		select {
		case msg := <-c.received:
			tokens := strings.Split(msg.Subject, ".")
			switch {
			case len(tokens) >= 6 && tokens[3] == "CREATE":
				var body struct {
					Action string `json:"action"`
				}
				if err := json.Unmarshal(msg.Data, &body); err != nil {
					t.Fatal(err)
				}
				if body.Action != "update" {
					c.creates = append(c.creates, tokens[5])
				}
			case len(tokens) >= 7 && tokens[3] == "DURABLE" && tokens[4] == "CREATE":
				c.creates = append(c.creates, tokens[6])
			}
		default:
			return slices.Clone(c.creates)
		}
	}
}
