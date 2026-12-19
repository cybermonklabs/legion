package cistore

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A held command puts the bucket barrier's key, hold.barrier, into the CI bucket with its hold id
// as the plain value (holdrecord.Barrier). The store's watcher keeps no row of it and logs no
// undecodable value for it. An unreadable value stored under a record's key after the barrier is
// the control: the watcher delivers in order, so once its warning is logged the barrier was
// delivered before it.
func TestTheHoldBarrierKeyIsNoCIRecord(t *testing.T) {
	logs := &logtest.Buffer{}
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, err := Open(t.Context(), conn, logging.NewWithWriter("test", logs), WithReplicas(1), WithTTL(time.Hour))
	if err != nil {
		t.Fatalf("open cistore: %v", err)
	}
	t.Cleanup(func() { forgetTestSummarizer(s) })
	if err := s.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("cache not ready: %v", err)
	}
	if _, err := s.watcher.KV().Put(kvrecords.HoldBarrierKey, []byte("hold-123")); err != nil {
		t.Fatalf("put the barrier key: %v", err)
	}
	control := head{"example-org", "example-repo", "56", "5e1d000000000000000000000000000000000056"}.key()
	if _, err := s.watcher.KV().Put(control, []byte("{")); err != nil {
		t.Fatalf("put the control's unreadable value: %v", err)
	}
	logtest.AwaitLogged(t, logs, "the watcher's warning for the control's unreadable value",
		"cistore watch evicted malformed value", control)

	s.mu.RLock()
	_, cached := s.cache.Get(kvrecords.HoldBarrierKey)
	s.mu.RUnlock()
	if cached {
		t.Fatalf("the CI cache holds a row of %s", kvrecords.HoldBarrierKey)
	}
	if lines := logs.Lines(kvrecords.HoldBarrierKey); lines != "" {
		t.Fatalf("the store logged the barrier key:\n%s", lines)
	}
}
