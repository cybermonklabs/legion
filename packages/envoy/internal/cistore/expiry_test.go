package cistore

import (
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// expiredHead opens a store over a bucket of a 3 s MaxAge, records one check run of h in the given
// status, and waits until the server has expired the record. The server removes it with no delete
// or purge marker, so the copy still holds its row and its fence entry: expiredHead fails the test
// where it does not, since a drop then would be the watcher's, and the test would show nothing of
// the store's own expiry. The store has not read the MaxAge yet (learnMaxAge). It answers the
// store and the connection it opened, which a caller that has the store read the bucket again
// (Rewatch) needs.
func expiredHead(t *testing.T, h head, status, conclusion string) (*Store, *natsgo.Conn) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s := openStoreWithTTL(t, conn, 3*time.Second)
	t.Cleanup(s.StopWatch)
	if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "902", "https://example.test/902", status, conclusion, "2026-11-22T00:05:00Z"); err != nil {
		t.Fatalf("record the check run: %v", err)
	}
	waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, 1)
	testwait.Until(t, "the server to expire the record by the bucket's MaxAge", func() (string, bool) {
		_, err := s.kv().WatchHandle().Get(testnats.Context(t), h.key())
		return fmt.Sprint(err), errors.Is(err, jetstream.ErrKeyNotFound)
	})
	if rows, fenced := copyHolds(s, h.key()); !rows || !fenced {
		t.Fatalf("the copy holds a row %t and a fence entry %t of the expired record before the store read the MaxAge, want both: the expiry delivered something", rows, fenced)
	}
	return s, conn
}

// copyHolds reports whether the copy holds a row of key, read under the store's lock and never
// through cached, which drops an expired row itself, and whether its fence holds an entry at all.
func copyHolds(s *Store, key string) (row, fenced bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, row = s.cache.Get(key)
	return row, s.cache.FenceLen() != 0
}

// A summary pass that files a key whose record the bucket's MaxAge expired drops its row: the server
// removes the record with no delete or purge marker, so the watcher delivers nothing, and the row
// would otherwise stand until the copy's next whole read of the bucket.
func TestAPassDropsTheRowOfARecordTheBucketsMaxAgeExpired(t *testing.T) {
	h := head{owner: "example-org", repo: "example-repo", number: "78", sha: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	s, _ := expiredHead(t, h, "in_progress", "")
	if err := s.learnMaxAge(); err != nil {
		t.Fatalf("read the bucket's MaxAge: %v", err)
	}
	runSummaryTick(s, &recPub{}, time.Second, logging.New("test"))
	if row, _ := copyHolds(s, h.key()); row {
		t.Fatal("the copy still holds the row of an expired record after a pass that filed it")
	}
}

// The expiry sweep drops the row of a record the bucket's MaxAge expired that no pass reads again, a
// settled head's, and its fence entry with it, so the fence does not grow by one key for each head
// the bucket expires between two completed reads of the whole bucket, which the CI watcher makes
// only at a start, a reconnect or a rebuild. It drops neither before the store has read the
// bucket's MaxAge.
func TestTheExpirySweepDropsAnExpiredRowAndItsFenceEntryOnceItKnowsTheMaxAge(t *testing.T) {
	h := head{owner: "example-org", repo: "example-repo", number: "79", sha: "cccccccccccccccccccccccccccccccccccccccc"}
	s, _ := expiredHead(t, h, "completed", "success")
	s.sweepExpired()
	if row, fenced := copyHolds(s, h.key()); !row || !fenced {
		t.Fatalf("the sweep dropped the row (%t kept) or the fence entry (%t kept) before the store read the bucket's MaxAge", row, fenced)
	}
	if err := s.learnMaxAge(); err != nil {
		t.Fatalf("read the bucket's MaxAge: %v", err)
	}
	s.sweepExpired()
	if row, fenced := copyHolds(s, h.key()); row || fenced {
		t.Fatalf("after the sweep the copy holds a row %t and a fence entry %t of the expired record, want neither", row, fenced)
	}
}
