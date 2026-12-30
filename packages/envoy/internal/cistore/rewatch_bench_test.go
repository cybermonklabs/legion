package cistore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rewatchBenchChecks = 8

type benchWarmUp struct {
	Entries   int64  `json:"entries"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Outcome   string `json:"outcome"`
}

type warmUpWriter struct{ warmUps chan<- benchWarmUp }

func (w warmUpWriter) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte(`"msg":"cistore cache warm-up"`)) {
		return len(p), nil
	}
	var line benchWarmUp
	if err := json.Unmarshal(p, &line); err != nil {
		return 0, err
	}
	w.warmUps <- line
	return len(p), nil
}

func awaitBenchWarmUp(b testing.TB, warmUps <-chan benchWarmUp) benchWarmUp {
	b.Helper()
	line := testwait.Receive(b, "the store's next cistore cache warm-up line", warmUps)
	if line.Outcome != "completed" && line.Outcome != "resumed" {
		b.Fatalf("warm-up ended %q after %d entries, want completed or resumed", line.Outcome, line.Entries)
	}
	return line
}

func benchProcessCPU(b *testing.B) time.Duration {
	b.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		b.Fatalf("getrusage: %v", err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func benchRecord(b testing.TB, i int) (string, []byte) {
	b.Helper()
	st := State{
		Owner:       "example-org",
		Repo:        "example-repo",
		Number:      fmt.Sprint(10000 + i),
		SHA:         fmt.Sprintf("%040x", i),
		Checks:      map[string]Check{},
		Suites:      map[string]Suite{},
		LastEventAt: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC).UnixMilli(),
		Generation:  1,
	}
	for c := range rewatchBenchChecks {
		runID := uint64(90000000000 + i*rewatchBenchChecks + c)
		st.Checks[fmt.Sprintf("ci / test-shard-%02d", c)] = Check{
			Name:       fmt.Sprintf("ci / test-shard-%02d", c),
			CheckRunID: checkRunID(runID),
			URL:        fmt.Sprintf("https://github.com/example-org/example-repo/actions/runs/%d/job/%d", 18000000000+i, runID),
			Status:     "completed",
			Conclusion: "success",
			ObservedAt: "2026-10-27T12:00:00Z",
		}
	}
	st.Suites["41000000000"] = Suite{ID: "41000000000", AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-10-27T12:00:00Z"}
	value, err := encodeRecord(&st)
	if err != nil {
		b.Fatalf("encode record %d: %v", i, err)
	}
	return Key(st.Owner, st.Repo, st.Number, st.SHA), value
}

func fillCIBucket(b *testing.B, conn *natsgo.Conn, kv bus.KeyValue, keys int) {
	b.Helper()
	if keys == 0 {
		return
	}
	js, err := conn.JetStream(natsgo.PublishAsyncMaxPending(1024))
	if err != nil {
		b.Fatalf("jetstream: %v", err)
	}
	end, bounded := testwait.GiveUpAt(b)
	for i := range keys {
		key, value := benchRecord(b, i)
		if _, err := js.PublishAsync("$KV."+kv.Bucket()+"."+key, value, stallWait(end, bounded)); err != nil {
			b.Fatalf("publish record %d: %v", i, err)
		}
	}
	acknowledged := js.PublishAsyncComplete()
	testwait.Until(b, fmt.Sprintf("the %d asynchronous publishes of the benchmark's records to be acknowledged (the reading is how many are pending)", keys), func() (int, bool) {
		select {
		case <-acknowledged:
			return 0, true
		default:
			return js.PublishAsyncPending(), false
		}
	})
	status, err := kv.WatchHandle().Status(testnats.Context(b))
	if err != nil {
		b.Fatalf("bucket status: %v", err)
	}
	if got := status.Values(); got != uint64(keys) {
		b.Fatalf("bucket holds %d values, want %d", got, keys)
	}
}

func stallWait(end time.Time, bounded bool) natsgo.PubOpt {
	if !bounded {
		return natsgo.StallWait(time.Duration(math.MaxInt64))
	}
	return natsgo.StallWait(max(time.Until(end), time.Nanosecond))
}

func TestCIStoreRewatchResumesOnlyWithContinuity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		gap    bool
		policy string
		start  uint64
	}{
		{name: "continuous", policy: "by_start_sequence", start: 3},
		{name: "missing delete marker", gap: true, policy: "last_per_subject"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			cluster := testnats.StartCluster(t, 3)
			uri := cluster.URL()
			writer := bustest.Connect(t, uri)
			t.Cleanup(writer.Close)
			js, err := writer.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			kv, err := bus.EnsureKeyValue(ctx, writer, js, &natsgo.KeyValueConfig{
				Bucket: bus.CIStateBucket, Replicas: 3, Storage: natsgo.FileStorage, TTL: time.Hour,
			})
			if err != nil {
				t.Fatal(err)
			}
			cluster.AwaitBucket(t, bus.CIStateBucket)
			put := func(i int) string {
				t.Helper()
				key, value := benchRecord(t, i)
				if _, err := kv.Put(key, value); err != nil {
					t.Fatalf("put CI record %d: %v", i, err)
				}
				return key
			}
			kept, deleted := put(1), put(2)
			old := testnats.Connect(t, uri)
			t.Cleanup(old.Close)
			store := openStore(t, old)
			t.Cleanup(store.StopWatch)
			if err := store.watcher.WaitFollowing(ctx); err != nil {
				t.Fatalf("wait for initial full read: %v", err)
			}
			if _, found := store.cached(kept); !found {
				t.Fatal("initial copy did not hold the unchanged CI record")
			}
			if _, found := store.cached(deleted); !found {
				t.Fatal("initial copy did not hold the CI record to delete")
			}
			store.Disconnected()
			old.Close()
			if err := kv.DeleteWithin(ctx, deleted); err != nil {
				t.Fatal(err)
			}
			added := put(3)
			if tc.gap {
				if err := js.PurgeStream("KV_"+bus.CIStateBucket, &natsgo.StreamPurgeRequest{Sequence: 4}, natsgo.Context(ctx)); err != nil {
					t.Fatal(err)
				}
			}
			creates := testnats.FollowConsumerCreates(t, writer, "KV_"+bus.CIStateBucket)
			replacement := testnats.Connect(t, writer.ConnectedUrl())
			t.Cleanup(replacement.Close)
			if err := store.Rewatch(ctx, replacement); err != nil {
				t.Fatal(err)
			}
			if err := store.watcher.WaitFollowing(ctx); err != nil {
				t.Fatalf("wait for the replacement watch: %v", err)
			}
			got := creates.Take(t)
			if len(got) != 1 || got[0].DeliverPolicy != tc.policy || got[0].OptStartSeq != tc.start {
				t.Fatalf("replacement consumer creates = %+v, want one with policy %q and start %d", got, tc.policy, tc.start)
			}
			if _, found := store.cached(kept); found == tc.gap {
				t.Fatalf("unchanged row present = %v, want %v", found, !tc.gap)
			}
			if _, found := store.cached(deleted); found {
				t.Fatal("the CI record deleted while disconnected is still cached")
			}
			if _, found := store.cached(added); !found {
				t.Fatal("the CI record added while disconnected is absent")
			}
		})
	}
}

func BenchmarkRewatch(b *testing.B) {
	for _, keys := range []int{0, 1000, 25000, 73000} {
		b.Run(fmt.Sprintf("keys=%d", keys), func(b *testing.B) {
			benchmarkStoreRewatch(b, keys)
		})
	}
}

func benchmarkStoreRewatch(b *testing.B, keys int) {
	cluster := testnats.StartCluster(b, 3)
	uri := cluster.URL()
	conn := bustest.Connect(b, uri)
	b.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(b))
	if err != nil {
		b.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(testnats.Context(b), conn, js, &natsgo.KeyValueConfig{
		Bucket:   bus.CIStateBucket,
		Replicas: 3,
		Storage:  natsgo.FileStorage,
		TTL:      time.Hour,
	})
	if err != nil {
		b.Fatalf("CI bucket: %v", err)
	}
	cluster.AwaitBucket(b, bus.CIStateBucket)
	changedKey, sample := benchRecord(b, 0)
	b.Logf("each record is %d bytes", len(sample))
	fillCIBucket(b, conn, kv, keys)

	warmUps := make(chan benchWarmUp, 4)
	previous := testnats.Connect(b, uri)
	b.Cleanup(func() { previous.Close() })
	s, err := Open(b.Context(), previous, logging.NewWithWriter("bench", warmUpWriter{warmUps: warmUps}), WithReplicas(3), WithTTL(time.Hour))
	if err != nil {
		b.Fatalf("open cistore: %v", err)
	}
	b.Cleanup(s.StopWatch)
	if err := s.watcher.WaitFollowing(testwait.Context(b)); err != nil {
		b.Fatalf("cache not ready: %v", err)
	}
	if line := awaitBenchWarmUp(b, warmUps); line.Entries != int64(keys) {
		b.Fatalf("first warm-up delivered %d entries, want %d", line.Entries, keys)
	}
	s.mu.RLock()
	got := s.cache.Len()
	s.mu.RUnlock()
	if got != keys {
		b.Fatalf("store cached %d records, want %d: a benchmark record does not decode", got, keys)
	}

	b.ReportAllocs()
	var entries int64
	cpuBefore := benchProcessCPU(b)
	for b.Loop() {
		s.Disconnected()
		previous.Close()
		revision, err := kv.Put(changedKey, sample)
		if err != nil {
			b.Fatalf("write the CI record during the outage: %v", err)
		}
		previous = testnats.Connect(b, uri)
		if err := s.Rewatch(testwait.Context(b), previous); err != nil {
			b.Fatalf("Rewatch: %v", err)
		}
		line := awaitBenchWarmUp(b, warmUps)
		if line.Outcome != "resumed" || line.Entries != 1 {
			b.Fatalf("reconnect warm-up = %q with %d puts, want resumed with one put", line.Outcome, line.Entries)
		}
		if line.ElapsedMS >= (2 * time.Minute).Milliseconds() {
			b.Fatalf("reconnect warm-up took %d ms, want under the 120-second serving limit", line.ElapsedMS)
		}
		s.mu.RLock()
		held := s.cache.Len()
		s.mu.RUnlock()
		if held != max(keys, 1) {
			b.Fatalf("reconnect left %d cached rows, want %d", held, max(keys, 1))
		}
		if row, found := s.cached(changedKey); !found || row.Revision != revision {
			b.Fatalf("reconnect left revision %d (found %v), want revision %d", row.Revision, found, revision)
		}
		b.Logf("replayed revision %d in %d ms and kept %d cached rows", revision, line.ElapsedMS, held)
		entries += line.Entries
	}
	cpu := benchProcessCPU(b) - cpuBefore
	b.ReportMetric(float64(entries)/float64(b.N), "entries/op")
	b.ReportMetric(float64(cpu)/float64(time.Millisecond)/float64(b.N), "cpu-ms/op")
}
