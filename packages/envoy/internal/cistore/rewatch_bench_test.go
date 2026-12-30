package cistore

import (
	"bytes"
	"encoding/json"
	"errors"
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
		name        string
		purge       bool
		purgeOlder  bool
		expireOlder bool
		gap         bool
		replaceTail bool
		missingBase bool
		policies    []string
	}{
		{name: "continuous", policies: []string{"by_start_sequence"}},
		{name: "the last record is replaced", replaceTail: true, policies: []string{"by_start_sequence"}},
		{name: "missing delete marker inside replay", gap: true, policies: []string{"by_start_sequence", "last_per_subject"}},
		{name: "replaced last record with no saved predecessor", missingBase: true, policies: []string{"last_per_subject"}},
		{name: "purged before a new write", purge: true, policies: []string{"last_per_subject"}},
		{name: "purged older key with both saved revisions intact", purgeOlder: true, policies: []string{"by_start_sequence", "last_per_subject"}},
		{name: "older key expires through retention", expireOlder: true, policies: []string{"by_start_sequence"}},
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
			ttl := time.Hour
			if tc.expireOlder {
				ttl = 6 * time.Second
			}
			kv, err := bus.EnsureKeyValue(ctx, writer, js, &natsgo.KeyValueConfig{
				Bucket: bus.CIStateBucket, Replicas: 3, Storage: natsgo.FileStorage, TTL: ttl,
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
			var older string
			if tc.purgeOlder || tc.expireOlder {
				older = put(4)
				if tc.expireOlder {
					seeded := time.Now()
					testwait.Until(t, "the older record to reach half its retention age", func() (time.Duration, bool) {
						age := time.Since(seeded)
						return age, age >= ttl/2
					})
				}
			}
			deleted, kept := put(2), put(1)
			if tc.missingBase {
				put(1)
			}
			old := testnats.Connect(t, uri)
			t.Cleanup(old.Close)
			store := openStoreWithTTL(t, old, ttl)
			t.Cleanup(store.StopWatch)
			if err := store.watcher.WaitFollowing(ctx); err != nil {
				t.Fatalf("wait for initial full read: %v", err)
			}
			epoch := store.watcher.Epoch()
			if _, found := store.cached(older); older != "" && !found {
				t.Fatal("initial copy did not hold the older CI record")
			}
			if _, found := store.cached(kept); !found {
				t.Fatal("initial copy did not hold the unchanged CI record")
			}
			if _, found := store.cached(deleted); !found {
				t.Fatal("initial copy did not hold the CI record to delete")
			}
			store.Disconnected()
			old.Close()
			stream := "KV_" + bus.CIStateBucket
			if tc.purge {
				if err := js.PurgeStream(stream, natsgo.Context(ctx)); err != nil {
					t.Fatal(err)
				}
			} else if tc.purgeOlder {
				subject := "$KV." + bus.CIStateBucket + "." + older
				if err := js.PurgeStream(stream, &natsgo.StreamPurgeRequest{Subject: subject}, natsgo.Context(ctx)); err != nil {
					t.Fatal(err)
				}
			} else if tc.expireOlder {
				testwait.Until(t, "the broker to expire the old key", func() (error, bool) {
					_, err := kv.NewestFromLeader(ctx, older)
					return err, errors.Is(err, natsgo.ErrKeyNotFound)
				})
			} else if tc.replaceTail || tc.missingBase {
				key, value := benchRecord(t, 1)
				if _, err := kv.Put(key, value); err != nil {
					t.Fatal(err)
				}
			} else if err := kv.DeleteWithin(ctx, deleted); err != nil {
				t.Fatal(err)
			}
			var added string
			if !tc.expireOlder {
				added = put(3)
			}
			if older != "" {
				for i, key := range []string{deleted, kept} {
					rev := uint64(i + 2)
					entry, err := kv.StoredRevisionFromLeader(ctx, rev)
					if err != nil || entry.Key() != key {
						t.Fatalf("broker no longer holds %q at revision %d: %v, %v", key, rev, entry, err)
					}
				}
			}
			if tc.gap {
				subject := "$KV." + bus.CIStateBucket + "." + deleted
				if err := js.PurgeStream(stream, &natsgo.StreamPurgeRequest{Subject: subject}, natsgo.Context(ctx)); err != nil {
					t.Fatal(err)
				}
				state, err := kv.ReadStreamState(ctx)
				if err != nil || state.FirstSeq != 2 || state.LastSeq != 4 || state.Msgs != 2 {
					t.Fatalf("broker after removing the marker = %+v, %v, want only sequences 2 and 4", state, err)
				}
			}
			creates := testnats.FollowConsumerCreates(t, writer, stream)
			replacement := testnats.Connect(t, writer.ConnectedUrl())
			t.Cleanup(replacement.Close)
			if err := store.Rewatch(ctx, replacement); err != nil {
				t.Fatal(err)
			}
			if err := store.watcher.WaitFollowing(ctx); err != nil {
				t.Fatalf("wait for the replacement watch: %v", err)
			}
			store.mu.RLock()
			_, olderHeld := store.cache.Get(older)
			store.mu.RUnlock()
			if older != "" && olderHeld {
				t.Fatal("the older CI record removed while disconnected is still cached")
			}
			if tc.missingBase && store.watcher.Epoch() != epoch {
				t.Fatal("an unavailable replay boundary reset the epoch of the same bucket")
			}
			got := creates.Take(t)
			if len(got) != len(tc.policies) {
				t.Fatalf("replacement consumer creates = %+v, want policies %v", got, tc.policies)
			}
			for i, policy := range tc.policies {
				var start uint64
				if policy == "by_start_sequence" {
					start = 3
					if older != "" {
						start = 4
					}
				}
				if got[i].DeliverPolicy != policy || got[i].OptStartSeq != start {
					t.Fatalf("replacement consumer %d = %+v, want policy %q and start %d", i, got[i], policy, start)
				}
			}
			row, found := store.cached(kept)
			if found == tc.purge {
				t.Fatalf("last original row present = %v, want %v", found, !tc.purge)
			}
			var replacedAt uint64
			switch {
			case tc.replaceTail:
				replacedAt = 3
			case tc.missingBase:
				replacedAt = 4
			}
			if replacedAt != 0 && row.Revision != replacedAt {
				t.Fatalf("replaced last row has revision %d, want %d", row.Revision, replacedAt)
			}
			wantFirst := tc.replaceTail || older != "" || tc.missingBase
			if _, found := store.cached(deleted); found != wantFirst {
				t.Fatalf("original first row present = %v, want %v", found, wantFirst)
			}
			if _, found := store.cached(added); added != "" && !found {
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
	cluster := testnats.StartClusterPart(b, 3, 3)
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
	changedKey, sample := benchRecord(b, max(0, keys-1))
	alternateKey, alternateSample := benchRecord(b, 0)
	if keys == 0 {
		alternateKey, alternateSample = benchRecord(b, 1)
	}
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
	if keys > 0 {
		row, found := s.cached(changedKey)
		if !found || row.Revision != uint64(keys) {
			b.Fatalf("the first change must replace the saved revision %d; cached revision = %d (found %v)", keys, row.Revision, found)
		}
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
		wantRows := max(keys, min(int(entries)+1, 2))
		if held != wantRows {
			b.Fatalf("reconnect left %d cached rows, want %d", held, wantRows)
		}
		if row, found := s.cached(changedKey); !found || row.Revision != revision {
			b.Fatalf("reconnect left revision %d (found %v), want revision %d", row.Revision, found, revision)
		}
		b.Logf("replayed revision %d in %d ms and kept %d cached rows", revision, line.ElapsedMS, held)
		entries += line.Entries
		changedKey, alternateKey = alternateKey, changedKey
		sample, alternateSample = alternateSample, sample
	}
	cpu := benchProcessCPU(b) - cpuBefore
	b.ReportMetric(float64(entries)/float64(b.N), "entries/op")
	b.ReportMetric(float64(cpu)/float64(time.Millisecond)/float64(b.N), "cpu-ms/op")
}
