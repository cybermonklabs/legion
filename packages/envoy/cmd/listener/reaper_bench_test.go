package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// BenchmarkReap times one interest reaper pass over n live sessions, each with an interest and a
// session entry, with the liveness check the listener's reaper passes (main.go's StartReaper call).
// One case also has 20,000 stopped rows with ten topics each. The live sessions and the stopped
// rows still within their retention are kept, so a pass changes nothing and each op is the same pass.
func BenchmarkReap(b *testing.B) {
	for _, n := range []int{400, 1000, 3000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			benchmarkReap(b, n, 0)
		})
	}
	b.Run("n=3000/stopped=20000", func(b *testing.B) { benchmarkReap(b, 3000, 20000) })
}

// benchmarkReap seeds n live sessions and stopped rows past the grace allowance but within their
// retention. It checks the copy has all rows before timing the pass and requires an empty sweep.
// Every registry here stamps and judges on one clock that stands still (still), so no row ages
// past the grace allowance or its retention however long the benchmark runs, and each pass is
// the same pass.
// The bus client and every store it opens wait for each JetStream answer until the shared wait
// gives up (answeredRequests, untilGiveUp), not for the bus's and the stores' own waits, which one
// late answer among the setup's tens of thousands of writes and its cache reads could pass. The
// client's own bounds are held too (heldClient): its start's hang guard is the time left to the
// give-up, and its stream ensure and every bound it arms run on a clock nothing moves before then.
func benchmarkReap(b *testing.B, n, stopped int) {
	client, err := bus.ConnectOwningStream([]string{testnats.URL(b)}, heldClient(b, bus.WithReplicas(1))...)
	if err != nil {
		b.Fatalf("connect bus: %v", err)
	}
	b.Cleanup(func() { bustest.Close(b, client) })
	quiet := slog.New(slog.DiscardHandler)
	still := clocktest.New(time.Now())
	registry, err := store.Open(b.Context(), client.Conn, store.WithReplicas(1), store.WithLogger(quiet), store.WithRequestWait(untilGiveUp(b)), store.WithClock(still.Now), store.WithTimerClock(heldToTheGiveUp(b)))
	if err != nil {
		b.Fatalf("open registry: %v", err)
	}
	b.Cleanup(registry.StopWatch)
	// Every session stays live through every pass on a clock that stands still, however long the
	// benchmark runs, so each pass reaps nothing.
	sessions, err := session.OpenSessionRegistry(b.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionLogger(quiet),
		session.WithSessionClock(still.Now), session.WithSessionRequestWait(untilGiveUp(b)))
	if err != nil {
		b.Fatalf("open session registry: %v", err)
	}
	b.Cleanup(sessions.StopWatch)
	ctx := testwait.Context(b)
	if err := registry.WaitForCacheReady(ctx); err != nil {
		b.Fatalf("interest cache not ready: %v", err)
	}
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		b.Fatalf("session cache not ready: %v", err)
	}

	kv := rawInterestBucket(b, client)
	topics := make([]string, 10)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.team.bench-%d", i)
	}
	encodedTopics, err := json.Marshal(topics)
	if err != nil {
		b.Fatal(err)
	}
	stoppedAt := still.Now().Add(-time.Hour).UnixMilli()

	// Register the sessions from a few goroutines, so setup does not wait out 2n round trips one
	// after another. A worker that fails keeps draining ids, so the feed below never blocks.
	const workers = 16
	ids := make(chan string)
	errs := make(chan error, workers)
	var registering sync.WaitGroup
	for range workers {
		registering.Go(func() {
			var failed error
			for id := range ids {
				if failed != nil {
					continue
				}
				if strings.HasPrefix(id, "ses_bench_stopped_") {
					raw := fmt.Appendf(nil, `{"session_id":%q,"stopped":true,"topics":%s,"updated_at":%d}`, id, encodedTopics, stoppedAt)
					if _, err := kv.Put(id, raw); err != nil {
						failed = fmt.Errorf("store stopped interest %s: %w", id, err)
					}
					continue
				}
				if _, err := registry.Upsert(store.Interest{
					SessionID: id,
					MachineID: "bench-machine",
					Dir:       "/bench/" + id,
				}, []string{contracts.LegacyAgentSubject(id), "notifications.team.bench"}); err != nil {
					failed = fmt.Errorf("upsert interest %s: %w", id, err)
					continue
				}
				if err := sessions.Put(id, session.SessionEntry{
					MachineID:      "bench-machine",
					Dir:            "/bench/" + id,
					SelfSubscribed: true,
				}); err != nil {
					failed = fmt.Errorf("put session %s: %w", id, err)
				}
			}
			errs <- failed
		})
	}
	for i := range n {
		ids <- fmt.Sprintf("ses_reap_bench_%05d", i)
	}
	for i := range stopped {
		ids <- fmt.Sprintf("ses_bench_stopped_%05d", i)
	}
	close(ids)
	registering.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			b.Fatal(err)
		}
	}
	if got := sessions.CacheSize(); got != n {
		b.Fatalf("session cache holds %d sessions, want %d", got, n)
	}
	// Complete a scan so the benchmark does not measure a pass over only a fraction of the rows.
	if stopped != 0 {
		observer, err := store.Open(b.Context(), client.Conn, store.WithReplicas(1), store.WithLogger(quiet), store.WithRequestWait(untilGiveUp(b)), store.WithClock(still.Now), store.WithTimerClock(heldToTheGiveUp(b)))
		if err != nil {
			b.Fatalf("open a registry over the seeded rows: %v", err)
		}
		b.Cleanup(observer.StopWatch)
		if err := observer.WaitForCacheReady(ctx); err != nil {
			b.Fatalf("seeded interest cache not ready: %v", err)
		}
		registry = observer
	}
	// The interest copy's readiness also ends at a scan that timed out, which the watcher reads
	// again itself, so the rows are counted once the copy serves (List refuses with
	// kvwatch.ErrRefilling until a read of the bucket has completed). Incomplete counts remain
	// pending; any other read error fails immediately.
	testwait.Until(b, fmt.Sprintf("the interest copy to complete a read of its %d seeded rows", n+stopped), func() (string, bool) {
		rows, err := registry.List()
		if errors.Is(err, kvwatch.ErrRefilling) {
			return err.Error(), false
		}
		if err != nil {
			b.Fatalf("list the seeded interest cache: %v", err)
		}
		return fmt.Sprintf("%d rows, want %d", len(rows), n+stopped), len(rows) == n+stopped
	})

	isAlive := func(id string) (bool, error) { return sessionMayBeLive(clock.Real(), sessions, id) }
	b.ReportAllocs()
	for b.Loop() {
		sweep, err := registry.Reap(isAlive, 10*time.Minute)
		if err != nil {
			b.Fatalf("Reap: %v", err)
		}
		if sweep != (store.InterestSweep{}) {
			b.Fatalf("Reap changed interests: %+v", sweep)
		}
	}
}
