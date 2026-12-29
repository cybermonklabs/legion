package cistore

import (
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func expiredHead(t *testing.T, h head, status, conclusion string) (*Store, *natsgo.Conn) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	s := openStore(t, conn)
	t.Cleanup(s.StopWatch)
	if err := recordCheck(s, h.owner, h.repo, h.number, h.sha, "build", "902", "https://example.test/902", status, conclusion, "2026-11-22T00:05:00Z"); err != nil {
		t.Fatalf("record the check run: %v", err)
	}
	waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, 1)
	ctx := testnats.Context(t)
	js, err := conn.JetStream(natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	config := info.Config
	config.MaxAge = 250 * time.Millisecond
	config.Duplicates = min(config.Duplicates, config.MaxAge)
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("shorten the bucket's MaxAge: %v", err)
	}
	testwait.Until(t, "the server to expire the record by the bucket's MaxAge", func() (string, bool) {
		_, err := s.kv().WatchHandle().Get(ctx, h.key())
		return fmt.Sprint(err), errors.Is(err, jetstream.ErrKeyNotFound)
	})
	if rows, fenced := copyHolds(s, h.key()); !rows || !fenced {
		t.Fatalf("the copy holds a row %t and a fence entry %t of the expired record before the store read the MaxAge, want both: the expiry delivered something", rows, fenced)
	}
	return s, conn
}

func copyHolds(s *Store, key string) (row, fenced bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, row = s.cache.Get(key)
	return row, s.cache.FenceLen() != 0
}

func TestAPassDropsTheRowOfARecordTheBucketsMaxAgeExpired(t *testing.T) {
	t.Parallel()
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

func TestTheExpirySweepDropsAnExpiredRowAndItsFenceEntryOnceItKnowsTheMaxAge(t *testing.T) {
	t.Parallel()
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
