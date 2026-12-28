package bus

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func BenchmarkAnAnsweredLeaderRead(b *testing.B) {
	kv := benchBucketWithKey(b, "envoy_bench_leader")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := kv.GetFromLeader(context.Background(), "key"); err != nil {
			b.Fatalf("read the key from the leader: %v", err)
		}
	}
}

func BenchmarkAnAnsweredEdgeKeyRead(b *testing.B) {
	kv := benchBucketWithKey(b, "envoy_bench_edge", WithStreamMessageReads())
	b.ReportAllocs()
	for b.Loop() {
		if _, err := kv.Get("key"); err != nil {
			b.Fatalf("read the key: %v", err)
		}
	}
}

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
