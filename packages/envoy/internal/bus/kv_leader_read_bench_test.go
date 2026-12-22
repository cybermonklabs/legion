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
// reads a refused read needs (leaderMessage): the read every scan of a kvwatch watcher makes once
// (LastRevisionFromLeader) and every GetFromLeader caller makes per read. The server is the test's
// own, in the same process, so the time is that of the read's own work and one local round trip.
func BenchmarkAnAnsweredLeaderRead(b *testing.B) {
	client, err := Connect([]string{testnats.URL(b)}, WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		b.Fatalf("connect: %v", err)
	}
	b.Cleanup(client.Close)
	js, err := client.Conn.JetStream()
	if err != nil {
		b.Fatalf("open the JetStream context: %v", err)
	}
	kv, err := EnsureKeyValue(b.Context(), client.Conn, js, &nats.KeyValueConfig{Bucket: "envoy_bench_leader", Storage: nats.MemoryStorage})
	if err != nil {
		b.Fatalf("create the bucket: %v", err)
	}
	if _, err := kv.Put("key", []byte("value")); err != nil {
		b.Fatalf("store the key: %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := kv.GetFromLeader(context.Background(), "key"); err != nil {
			b.Fatalf("read the key from the leader: %v", err)
		}
	}
}

// BenchmarkTheRefusalReadsOfAnAnsweredSend is the cost each refusal path adds to a send the server
// answers, with the send itself a call that answers at once: refusedAfter, which the reads and
// writes of a key take, and refusedByContext, which a read from the leader takes, each on a
// connection a bus client owns and under a ctx with a deadline, as leaderMessage hands it one.
func BenchmarkTheRefusalReadsOfAnAnsweredSend(b *testing.B) {
	client, err := Connect([]string{testnats.URL(b)}, WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		b.Fatalf("connect: %v", err)
	}
	b.Cleanup(client.Close)
	subjects := func() []string { return []string{jsAPI("STREAM.MSG.GET", "KV_envoy_bench")} }
	ctx, cancel := context.WithTimeout(b.Context(), RequestTimeout)
	b.Cleanup(cancel)
	b.Run("refusedAfter", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := refusedAfter(client, subjects, func() (struct{}, error) { return struct{}{}, nil }); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("refusedByContext", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := refusedByContext(client, ctx, subjects, func(context.Context) (struct{}, error) { return struct{}{}, nil }); err != nil {
				b.Fatal(err)
			}
		}
	})
}
