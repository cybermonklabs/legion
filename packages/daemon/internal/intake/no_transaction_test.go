package intake

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type factLocks struct{ taken atomic.Int64 }

func (l *factLocks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "legion_take_exclusive(") || strings.Contains(data.SQL, "legion_take_trees(") {
		l.taken.Add(1)
	}
	return ctx
}

func (l *factLocks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestOnlyTheProjectsStoredNoticeTakesTheFactLock(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	locks := &factLocks{}
	traced := pool.Config().Copy()
	traced.ConnConfig.Tracer = locks
	counted, err := pgxpool.NewWithConfig(context.Background(), traced)
	if err != nil {
		t.Fatalf("open the counted pool: %v", err)
	}
	t.Cleanup(counted.Close)

	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		t.Logf("the consumer's log:\n%s", logs.String())
		for _, name := range fixedNames(spec.Project) {
			consumer, err := stream.Consumer(context.Background(), name)
			if err != nil {
				t.Logf("look up consumer %s: %v", name, err)
				continue
			}
			info, err := consumer.Info(context.Background())
			if err != nil {
				t.Logf("consumer %s info: %v", name, err)
				continue
			}
			t.Logf("%s delivered %d messages, through stream sequence %d, acknowledged through %d, with %d pending and %d redelivered",
				name, info.Delivered.Consumer, info.Delivered.Stream, info.AckFloor.Stream, info.NumPending, info.NumRedelivered)
		}
	})
	spec.AckWait = testwait.Remaining(t)
	stop := startConsume(t, js, spec, counted, writeHandler("applied", nil))
	defer stop()

	keptName := keptConsumerName(spec.Project)
	takenBefore, processedBefore, writesBefore := locks.taken.Load(), processedEvents(t, pool), writeCount(t, pool)
	own := expiredKeptNotice()
	for _, other := range keptNoticeCases() {
		if other.id != own.id {
			publishKeptNotice(t, js, other.subject, other.id, []byte(other.body))
		}
	}
	waitAcknowledged(t, stream, keptName, publishKeptNotice(t, js, keptNoticeOn(t, own, spec.Project), own.id, []byte(own.body)).Sequence)
	consumer, err := stream.Consumer(context.Background(), keptName)
	if err != nil {
		t.Fatalf("read %s: %v", keptName, err)
	}
	if delivered := consumer.CachedInfo().Delivered.Consumer; delivered != 1 {
		t.Fatalf("%s delivered %d notices, want the one stored for its own project", keptName, delivered)
	}
	if taken, processed, writes := locks.taken.Load(), processedEvents(t, pool), writeCount(t, pool); taken != takenBefore+1 || processed != processedBefore+1 || writes != writesBefore+1 {
		t.Fatalf("after the stored notices the fact lock was taken %d times, with %d processed events and %d handler writes; want %d, %d and %d: one more of each, for this project's notice alone",
			taken, processed, writes, takenBefore+1, processedBefore+1, writesBefore+1)
	}
}

func waitAcknowledged(t *testing.T, stream jetstream.Stream, consumer string, last uint64) {
	t.Helper()
	bound := testwait.Remaining(t)
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	testwait.WithinPolling(t, bound, testwait.Poll, consumer+" acknowledged every message", func() bool {
		item, err := stream.Consumer(ctx, consumer)
		if err != nil {
			return false
		}
		info, err := item.Info(ctx)
		return err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0 && info.NumPending == 0
	})
}

func processedEvents(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from processed_events`).Scan(&count); err != nil {
		t.Fatalf("count processed events: %v", err)
	}
	return count
}
