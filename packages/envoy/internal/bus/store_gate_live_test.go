//go:build natslive

package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gatedStream creates the bucket stream KV_gated, which takes atomic batches, and answers a client of
// it whose stores ask gate, made with options too, and one with no gate.
func gatedStream(t *testing.T, gate func(context.Context) error, options ...ConnectOption) (gated, reader *Client) {
	t.Helper()
	uri := testnats.URL(t)
	reader, _ = streamOn(t, uri, jetstream.StreamConfig{Name: "KV_gated", Subjects: []string{"$KV.gated.>"}, Storage: jetstream.MemoryStorage, AllowDirect: true, AllowAtomicPublish: true})
	return serverClient(t, uri, append(options, WithStoreGate(gate, nil))...), reader
}

// Each of the client's stored writes asks its store gate (WithStoreGate): while the gate answers an
// error the write answers that error and the stream stores nothing, and once it answers nil the same
// write is stored.
func TestAStoreGateThatAnswersAnErrorHoldsEachStoredWrite(t *testing.T) {
	t.Parallel()
	const stream, bucket = "KV_gated", "gated"
	held := errors.New("the gate holds stores")
	var closed atomic.Bool
	client, reader := gatedStream(t, func(context.Context) error {
		if closed.Load() {
			return held
		}
		return nil
	})
	key := func(name string) string { return "$KV." + bucket + "." + name }
	head, err := client.PutKey(testwait.Context(t), bucket, "head", []byte("head"))
	if err != nil {
		t.Fatalf("store the key the fenced write names: %v", err)
	}
	for _, row := range []struct {
		name  string
		store func(ctx context.Context) error
	}{
		{"PublishIfLastSubjectSequence", func(ctx context.Context) error {
			_, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: key("a"), Data: []byte("a")}, "", 0)
			return err
		}},
		{"PublishIfLastSubjectSequenceWithID", func(ctx context.Context) error {
			_, err := client.PublishIfLastSubjectSequenceWithID(ctx, stream, SubjectWrite{Subject: key("b"), Data: []byte("b")}, "", 0, "gated-b")
			return err
		}},
		{"UpdateKey", func(ctx context.Context) error {
			_, err := client.UpdateKey(ctx, bucket, "c", []byte("c"), 0)
			return err
		}},
		{"PutKey", func(ctx context.Context) error {
			_, err := client.PutKey(ctx, bucket, "d", []byte("d"))
			return err
		}},
		{"PutKeyIfSubjectAt", func(ctx context.Context) error {
			_, err := client.PutKeyIfSubjectAt(ctx, bucket, "e", []byte("e"), key("head"), head)
			return err
		}},
		{"PutKeyIfSubjectEmpty", func(ctx context.Context) error {
			_, err := client.PutKeyIfSubjectEmpty(ctx, bucket, "f", []byte("f"), key("absent"))
			return err
		}},
		{"StoreUnconditional", func(ctx context.Context) error {
			_, err := client.StoreUnconditional(ctx, stream, SubjectWrite{Subject: key("g"), Data: []byte("g")})
			return err
		}},
		{"StoreMessage", func(ctx context.Context) error {
			_, err := client.StoreMessage(ctx, stream, SubjectWrite{Subject: key("h"), Data: []byte("h")}, "gated-h")
			return err
		}},
		{"PublishBatch", func(ctx context.Context) error {
			_, err := client.PublishBatch(ctx, stream, []BatchMessage{{Subject: key("i"), Data: []byte("i")}, {Subject: key("j"), Data: []byte("j")}})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := streamLast(t, reader, stream)
			closed.Store(true)
			if err := row.store(testwait.Context(t)); !errors.Is(err, held) {
				t.Errorf("the write while the gate holds stores answered %v, want the gate's error", err)
			}
			if last := streamLast(t, reader, stream); last != before {
				t.Errorf("the stream's last sequence went from %d to %d while the gate held stores, want nothing stored", before, last)
			}
			closed.Store(false)
			if err := row.store(testwait.Context(t)); err != nil {
				t.Errorf("the write once the gate let it go: %v", err)
			}
			if last := streamLast(t, reader, stream); last <= before {
				t.Errorf("the stream's last sequence is still %d once the gate let the write go, want it stored", last)
			}
		})
	}
}

// A store gate that comes to answer an error between a batch's first message and its commit holds the
// commit, so the stream stores nothing of the batch.
func TestAStoreGateThatClosesDuringABatchHoldsItsCommit(t *testing.T) {
	t.Parallel()
	const stream = "KV_gated"
	held := errors.New("the gate holds stores")
	var asked atomic.Int64
	client, reader := gatedStream(t, func(context.Context) error {
		if asked.Add(1) > 1 {
			return held
		}
		return nil
	})
	_, err := client.PublishBatch(testwait.Context(t), stream, []BatchMessage{{Subject: "$KV.gated.a", Data: []byte("a")}, {Subject: "$KV.gated.b", Data: []byte("b")}})
	if !errors.Is(err, held) || errors.Is(err, ErrUnacknowledged) {
		t.Errorf("the batch whose commit the gate held answered %v, want the gate's error, and not that the stream may hold it", err)
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("the batch of two messages asked the gate %d times, want once for each", n)
	}
	if last := streamLast(t, reader, stream); last != 0 {
		t.Errorf("the stream stored up to %d of a batch whose commit the gate held, want nothing", last)
	}
}

// A store gate that lets a write go only once its caller's bound has ended sends nothing: neither
// where the call's own context ended, nor where the sending the caller bounds apart from its answer
// did, though the call still waits.
func TestAStoreGateThatOpensPastTheCallersBoundSendsNothing(t *testing.T) {
	t.Parallel()
	const stream = "KV_gated"
	batch := []BatchMessage{{Subject: "$KV.gated.batch", Data: []byte("late")}}
	write := SubjectWrite{Subject: "$KV.gated.write", Data: []byte("late")}
	for _, row := range []struct {
		name  string
		want  error
		store func(client *Client, live, bound context.Context) error
	}{
		{"a batch past its context", context.DeadlineExceeded, func(client *Client, _, bound context.Context) error {
			_, err := client.PublishBatch(bound, stream, batch)
			return err
		}},
		{"a batch past its sending", ErrBatchUnsent, func(client *Client, live, bound context.Context) error {
			_, err := client.PublishBatchSentWithin(live, bound, stream, batch)
			return err
		}},
		{"a conditional write past its context", context.DeadlineExceeded, func(client *Client, _, bound context.Context) error {
			_, err := client.PublishIfLastSubjectSequence(bound, stream, write, "", 0)
			return err
		}},
		{"a conditional write past its sending", ErrStoreUnsent, func(client *Client, live, bound context.Context) error {
			_, err := client.PublishIfLastSubjectSequenceSentWithin(live, bound, stream, write, "", 0)
			return err
		}},
		{"StoreMessage past its context", context.DeadlineExceeded, func(client *Client, _, bound context.Context) error {
			_, err := client.StoreMessage(bound, stream, write, "gated-late")
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := testwait.Context(t)
			var bound context.Context
			var asked atomic.Int32
			client, reader := gatedStream(t, func(context.Context) error {
				asked.Add(1)
				<-bound.Done()
				return nil
			})
			seen, err := reader.Connection().SubscribeSync("$KV.gated.>")
			if err != nil {
				t.Fatal(err)
			}
			if err := reader.Connection().FlushWithContext(live); err != nil {
				t.Fatal(err)
			}
			bound, cancel := context.WithTimeout(live, 100*time.Millisecond)
			defer cancel()
			if err := row.store(client, live, bound); !errors.Is(err, row.want) || errors.Is(err, ErrUnacknowledged) {
				t.Errorf("the write its gate let go past the bound answered %v, want %v, and not that the stream may hold it", err, row.want)
			}
			if n := asked.Load(); n != 1 {
				t.Errorf("the write asked its gate %d times, want once before its bound ended", n)
			}
			testwait.Span(t, 250*time.Millisecond, "a write that is not sent shows only as its absence")
			if n, _, err := seen.Pending(); err != nil || n != 0 {
				t.Errorf("%d messages went out past the bound (%v), want none", n, err)
			}
			if last := streamLast(t, reader, stream); last != 0 {
				t.Errorf("the stream stored up to %d past the bound, want nothing", last)
			}
		})
	}
}

// A write whose connection closes while its store gate waits was not sent, and says so: on a client
// made with WithoutReconnect it answers ErrConnectionEnded, never that the stream may hold it.
func TestAWriteWhoseConnectionClosesAsItsStoreGateWaitsWasNotSent(t *testing.T) {
	t.Parallel()
	const stream = "KV_gated"
	write := SubjectWrite{Subject: "$KV.gated.write", Data: []byte("closed")}
	for _, row := range []struct {
		name  string
		store func(ctx context.Context, client *Client) error
	}{
		{"a batch", func(ctx context.Context, client *Client) error {
			_, err := client.PublishBatch(ctx, stream, []BatchMessage{{Subject: write.Subject, Data: write.Data}})
			return err
		}},
		{"a conditional write", func(ctx context.Context, client *Client) error {
			_, err := client.PublishIfLastSubjectSequence(ctx, stream, write, "", 0)
			return err
		}},
		{"StoreMessage", func(ctx context.Context, client *Client) error {
			_, err := client.StoreMessage(ctx, stream, write, "gated-closed")
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var client *Client
			client, _ = gatedStream(t, func(context.Context) error {
				client.Connection().Close()
				return nil
			}, WithoutReconnect())
			if err := row.store(testwait.Context(t), client); !errors.Is(err, ErrConnectionEnded) || errors.Is(err, ErrUnacknowledged) {
				t.Errorf("the write whose connection closed as its gate waited answered %v, want %v, and not that the stream may hold it", err, ErrConnectionEnded)
			}
		})
	}
}
