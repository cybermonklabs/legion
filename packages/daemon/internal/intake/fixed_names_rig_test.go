package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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

func fixedNames(project string) []string {
	return []string{dispatchConsumerName(project), WakeConsumerName(project), keptConsumerName(project)}
}

func heldInfo(t testing.TB, stream jetstream.Stream, name string) *jetstream.ConsumerInfo {
	t.Helper()
	consumer, err := stream.Consumer(context.Background(), name)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read consumer %s: %v", name, err)
	}
	return consumer.CachedInfo()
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

func fetchSeqs(t testing.TB, stream jetstream.Stream, name string) []uint64 {
	t.Helper()
	consumer, err := stream.Consumer(context.Background(), name)
	if err != nil {
		t.Fatalf("bind %s: %v", name, err)
	}
	var seqs []uint64
	for {
		batch, err := consumer.Fetch(10, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			t.Fatalf("fetch from %s: %v", name, err)
		}
		n := 0
		for msg := range batch.Messages() {
			n++
			metadata, err := msg.Metadata()
			if err != nil {
				t.Fatalf("read a message's metadata: %v", err)
			}
			seqs = append(seqs, metadata.Sequence.Stream)
			if err := msg.DoubleAck(context.Background()); err != nil {
				t.Fatalf("ack stream sequence %d: %v", metadata.Sequence.Stream, err)
			}
		}
		if err := batch.Error(); err != nil {
			t.Fatalf("fetch from %s: %v", name, err)
		}
		if n == 0 {
			return seqs
		}
	}
}

func seqRange(from, through uint64) []uint64 {
	var seqs []uint64
	for seq := from; seq <= through; seq++ {
		seqs = append(seqs, seq)
	}
	return seqs
}

func publishWakes(t testing.TB, js jetstream.JetStream, n int) []uint64 {
	t.Helper()
	var seqs []uint64
	for i := range n {
		ack, err := js.Publish(context.Background(), legionWakeSubject, fmt.Appendf(nil, `{"kind":"message","role":"r","session":"s-%d","at":1}`, i))
		if err != nil {
			t.Fatalf("publish wake %d: %v", i, err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	return seqs
}
