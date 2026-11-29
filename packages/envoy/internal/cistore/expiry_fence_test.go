package cistore

import (
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The expiry sweep drops the fence entry of each record the bucket's MaxAge expired with its row,
// so the copy's revision fence does not grow by one key for each head the bucket expires between
// two completed reads of the whole bucket, which the CI watcher makes only at a start, a reconnect
// or a rebuild.
func TestTheExpirySweepLeavesNoFenceEntryOfAnExpiredRecord(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, err := Open(t.Context(), conn, logging.New("test"), WithReplicas(1), WithTTL(3*time.Second))
	if err != nil {
		t.Fatalf("open the store over a bucket of a 3 s MaxAge: %v", err)
	}
	t.Cleanup(s.StopWatch)
	if err := s.learnMaxAge(); err != nil {
		t.Fatalf("read the bucket's MaxAge: %v", err)
	}
	for i, sha := range []string{"dddddddddddddddddddddddddddddddddddddddd", "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"} {
		h := head{owner: "example-org", repo: "example-repo", number: fmt.Sprint(80 + i), sha: sha}
		if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", fmt.Sprint(904+i), "https://example.test/904", "completed", "success", "2026-11-22T00:05:00Z"); err != nil {
			t.Fatalf("record the finished check of head %d: %v", i+1, err)
		}
		waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, 1)
		testwait.Until(t, "the server to expire the record by the bucket's MaxAge", func() (string, bool) {
			_, err := s.kv().Get(h.key())
			return fmt.Sprint(err), errors.Is(err, natsgo.ErrKeyNotFound)
		})

		s.sweepExpired()
		s.mu.RLock()
		rows, fenced := s.cache.Len(), s.cache.FenceLen()
		s.mu.RUnlock()
		if rows != 0 || fenced != 0 {
			t.Fatalf("after the sweep of expired head %d the copy holds %d rows and %d fence entries, want none of either", i+1, rows, fenced)
		}
	}
}
