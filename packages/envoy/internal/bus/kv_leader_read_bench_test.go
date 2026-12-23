package bus

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
)

// BenchmarkAnAnsweredLeaderRead is the cost of a read from the bucket stream's leader that the
// server answers (GetFromLeader), on a connection a bus client owns, so the read takes the refusal
// reads a refused read needs (leaderGet): the read every scan of a kvwatch watcher makes once
// (LastRevisionFromLeader) and every GetFromLeader caller makes per read.
func BenchmarkAnAnsweredLeaderRead(b *testing.B) {
	kv := benchBucketWithKey(b, "envoy_bench_leader")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := kv.GetFromLeader(context.Background(), "key"); err != nil {
			b.Fatalf("read the key from the leader: %v", err)
		}
	}
}

// BenchmarkAnAnsweredEdgeKeyRead is the cost of a key read that the server answers on a handle of a
// client that reads by stream message gets (WithStreamMessageReads), as an edge listener reads
// every key: a Get sent to the stream's leader (streamMessageReads.read), which takes the refusal
// reads a refused read needs (leaderGet).
func BenchmarkAnAnsweredEdgeKeyRead(b *testing.B) {
	kv := benchBucketWithKey(b, "envoy_bench_edge", WithStreamMessageReads())
	b.ReportAllocs()
	for b.Loop() {
		if _, err := kv.Get("key"); err != nil {
			b.Fatalf("read the key: %v", err)
		}
	}
}

// benchBucketWithKey is bucket, holding one key, "key", on the connection of a bus client with
// options. The server is the package's shared NATS server, in the same process, under an account of
// the benchmark's own (testnats.URL), so a read's time is that of its own work and one local round
// trip.
func benchBucketWithKey(b *testing.B, bucket string, options ...ConnectOption) KeyValue {
	b.Helper()
	client, err := Connect([]string{testnats.URL(b)}, append([]ConnectOption{WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))}, options...)...)
	if err != nil {
		b.Fatalf("connect: %v", err)
	}
	b.Cleanup(client.Close)
	js, err := client.Conn.JetStream()
	if err != nil {
		b.Fatalf("open the JetStream context: %v", err)
	}
	kv, err := EnsureKeyValue(b.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
	if err != nil {
		b.Fatalf("create the bucket: %v", err)
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		b.Fatalf("store the key: %v", err)
	}
	return kv
}
