package bus

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoredWriteNoStreamTakesIsErrNoStreamResponder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		write func(context.Context, *Client, SubjectWrite) (uint64, error)
	}{
		{"StoreMessage", func(ctx context.Context, client *Client, msg SubjectWrite) (uint64, error) {
			ack, err := client.StoreMessage(ctx, "NO_RESPONDER", msg, "publication-1")
			return ack.Sequence, err
		}},
		{"PublishIfLastSubjectSequence", func(ctx context.Context, client *Client, msg SubjectWrite) (uint64, error) {
			return client.PublishIfLastSubjectSequence(ctx, "NO_RESPONDER", msg, "", 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const subject = "uncaptured.record"
			uri := testnats.URL(t)
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			js, err := admin.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddStream(&nats.StreamConfig{Name: "NO_RESPONDER", Subjects: []string{"captured.>"}, Storage: nats.MemoryStorage}); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var requests []testnats.ProxyOperation
			proxy := testnats.StartProxy(t, uri, testnats.WithOperationRecorder(func(operation testnats.ProxyOperation) {
				if operation.Direction == testnats.FromClient && operation.Subject == subject && (operation.Verb == "PUB" || operation.Verb == "HPUB") {
					mu.Lock()
					requests = append(requests, operation)
					mu.Unlock()
				}
			}))
			conn := testnats.Connect(t, proxy.URL())
			t.Cleanup(conn.Close)
			client := &Client{Conn: conn}
			ctx := testwait.Context(t)

			sequence, err := row.write(ctx, client, SubjectWrite{Subject: subject, Data: []byte("record")})
			if !errors.Is(err, ErrNoStreamResponder) || !errors.Is(err, nats.ErrNoResponders) {
				t.Errorf("the write no stream took = %v, want ErrNoStreamResponder wrapping nats.ErrNoResponders", err)
			}
			if errors.Is(err, ErrStreamRefused) || errors.Is(err, ErrUnacknowledged) {
				t.Errorf("the write no stream took = %v, want neither ErrStreamRefused nor ErrUnacknowledged", err)
			}
			if sequence != 0 {
				t.Errorf("the write no stream took answered sequence %d, want 0", sequence)
			}
			if err := client.Flush(ctx); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			count := len(requests)
			var reply string
			if count == 1 {
				reply = requests[0].Reply
			}
			mu.Unlock()
			if count != 1 || reply == "" {
				t.Errorf("the write sent %d publishes with reply %q, want one request", count, reply)
			}
			info, err := js.StreamInfo("NO_RESPONDER")
			if err != nil {
				t.Fatal(err)
			}
			if info.State.Msgs != 0 || info.State.LastSeq != 0 {
				t.Errorf("the stream holds %d messages with last sequence %d, want nothing stored", info.State.Msgs, info.State.LastSeq)
			}
		})
	}
}
