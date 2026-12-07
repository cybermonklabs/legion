package cistore

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The CI store drops a read barrier (bus.BarrierKey), the delete marker every read writes
// (bus.KeyValue.WriteBarrier): its copy keeps no row and no fence for it. A CI record's key is
// `<owner>.<repo>.pr<number>.<sha>` (Key), so it is never the barrier's.
func TestTheCIStoreDropsTheReadBarrier(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	kv := s.watcher.KV()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := kv.WriteBarrier(ctx); err != nil {
		t.Fatalf("write a read barrier: %v", err)
	}
	// Written to the bucket directly, so only the watcher's delivery, which follows the barrier's,
	// brings it to the copy.
	key := Key("example-org", "example-repo", "1", "abc123")
	raw, err := json.Marshal(State{Owner: "example-org", Repo: "example-repo", Number: "1", SHA: "abc123", LastEventAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("encode the state: %v", err)
	}
	if _, err := kv.Put(key, raw); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
	testwait.Eventually(t, "the watcher's delivery of "+key, func() bool {
		s.mu.RLock()
		defer s.mu.RUnlock()
		_, delivered := s.cache.Get(key)
		return delivered
	})
	s.mu.RLock()
	_, row := s.cache.Get(bus.BarrierKey)
	fence := s.cache.FenceFor(s.watcher.Epoch(), bus.BarrierKey)
	s.mu.RUnlock()
	if row || fence != 0 {
		t.Errorf("the CI copy holds the barrier: row %v, fence %d", row, fence)
	}
}

// Dispatch's watch of the verify requests (VerifyWatch) drops a read barrier too. Its consumer is
// filtered to the verify keys and to the barrier's key (kvwatch.WithKeys), so it delivers each
// barrier the bucket holds: the one the CI store's own read left there before the watch's read
// began, which that read's scan streams past, and one written while the copy follows the bucket.
// The copy keeps no row and no fence for either, and the read's warm-up counts the first as no
// marker beside the one request it delivered.
func TestTheVerifyWatchDropsTheReadBarrier(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	kv := s.watcher.KV()
	ctx := testwait.Context(t)
	if _, err := kv.WriteBarrier(ctx); err != nil {
		t.Fatalf("write a read barrier: %v", err)
	}
	before := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "86", SHA: "abc0000000000000000000000000000000008601"}
	if _, err := s.requestVerify(ctx, before, 1); err != nil {
		t.Fatalf("write the verify request of %s: %v", before.SHA, err)
	}
	logs := &logtest.Buffer{}
	requests := NewVerifyWatch(logging.New("dispatch"), kvwatch.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	ended := testwait.Context(t)
	t.Cleanup(func() { requests.End(ended) })
	listed, err := requests.list(ctx, kv)
	if err != nil || len(listed) != 1 || listed[0].Head != before {
		t.Fatalf("the watch's first listing = %+v, %v; want the one request of %s", listed, err, before.SHA)
	}
	warmUp, ok := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
		return line["msg"] == "ci verify requests cache warm-up"
	})
	if !ok || warmUp["entries"] != float64(1) || warmUp["delete_markers"] != float64(0) {
		t.Errorf("the watch's warm-up over a request and a barrier = %v (logged %v), want 1 entry and no delete marker", warmUp, ok)
	}

	if _, err := kv.WriteBarrier(ctx); err != nil {
		t.Fatalf("write a read barrier while the copy follows: %v", err)
	}
	after := contracts.CIHead{Owner: "example-org", Repo: "example-repo", Number: "86", SHA: "abc0000000000000000000000000000000008602"}
	if _, err := s.requestVerify(ctx, after, 1); err != nil {
		t.Fatalf("write the verify request of %s: %v", after.SHA, err)
	}
	afterKey := verifyKey(after.Owner, after.Repo, after.Number, after.SHA)
	testwait.Eventually(t, "the watch's delivery of the request written after the barrier", func() bool {
		requests.mu.Lock()
		defer requests.mu.Unlock()
		_, delivered := requests.requests.Get(afterKey)
		return delivered
	})
	requests.mu.Lock()
	_, row := requests.requests.Get(bus.BarrierKey)
	fence := requests.requests.FenceFor(requests.watcher.Epoch(), bus.BarrierKey)
	requests.mu.Unlock()
	if row || fence != 0 {
		t.Errorf("the verify watch's copy holds the barrier: row %v, fence %d", row, fence)
	}
}
