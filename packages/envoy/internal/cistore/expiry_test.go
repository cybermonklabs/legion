package cistore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestTheExpiryPassReadsTheMaxAgeAgainAtThePeriodsWithExpiryPeriodsSets(t *testing.T) {
	const period = 50 * time.Millisecond
	readAgain := func(t *testing.T, s *Store, want time.Duration) {
		t.Helper()
		began := time.Now()
		testwait.Until(t, fmt.Sprintf("the expiry pass to hold a MaxAge of %s", want), func() (int64, bool) {
			held := s.maxAge.Load()
			return held, held == want.Milliseconds()
		})
		if took := time.Since(began); took > 5*time.Second {
			t.Fatalf("the expiry pass held a MaxAge of %s only %s on: it read the bucket no sooner than its default period", want, took)
		}
	}
	jetStream := func(t *testing.T, conn *natsgo.Conn) natsgo.JetStreamContext {
		t.Helper()
		js, err := conn.JetStream(natsgo.Context(testnats.Context(t)))
		if err != nil {
			t.Fatalf("open JetStream: %v", err)
		}
		return js
	}
	startLoop := func(t *testing.T, s *Store) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		done := StartSummaryLoop(ctx, s, &recPub{}, time.Second, time.Second, nil, logging.New("test"))
		t.Cleanup(func() {
			cancel()
			<-done
		})
	}
	t.Run("after a pass that read the MaxAge", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		t.Cleanup(cleanup)
		s := openStore(t, conn, WithExpiryPeriods(time.Hour, period))
		t.Cleanup(s.StopWatch)
		startLoop(t, s)
		readAgain(t, s, time.Hour)
		js := jetStream(t, conn)
		info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
		if err != nil {
			t.Fatalf("read the bucket's stream: %v", err)
		}
		config := info.Config
		config.MaxAge = 7 * time.Second
		config.Duplicates = min(config.Duplicates, config.MaxAge)
		if _, err := js.UpdateStream(&config); err != nil {
			t.Fatalf("shorten the bucket's MaxAge: %v", err)
		}
		readAgain(t, s, 7*time.Second)
	})
	t.Run("after a pass that read no MaxAge", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		t.Cleanup(cleanup)
		logs := &logtest.Buffer{}
		s := openStoreLogging(t, conn, logging.NewWithWriter("test", logs), WithExpiryPeriods(period, time.Hour))
		t.Cleanup(s.StopWatch)
		js := jetStream(t, conn)
		if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
			t.Fatalf("delete the bucket: %v", err)
		}
		startLoop(t, s)
		logtest.AwaitLogged(t, logs, "the expiry pass's read of the deleted bucket", "MaxAge")
		if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, TTL: 7 * time.Second}); err != nil {
			t.Fatalf("make the bucket again: %v", err)
		}
		readAgain(t, s, 7*time.Second)
	})
}
