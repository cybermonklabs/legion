package intake

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARestoredStreamStartsANewEpochAtItsFirstMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	feed := capturedFeed(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.ReadDispatchEvent = feed.read
	spec.CheckpointEvery = 100 * time.Millisecond
	var logReads atomic.Int32
	spec.ReadDispatchLog = func(_ context.Context, after int64, limit int) ([]json.RawMessage, error) {
		logReads.Add(1)
		// The repair reads from at or below its cursor, event 1: Dispatch can publish an event of
		// one issue after a later event of another (dispatchReorderWindow).
		if after > 1 || limit != repairPage {
			t.Errorf("event log after=%d limit=%d, want at most 1 and %d", after, limit, repairPage)
		}
		return []json.RawMessage{}, nil
	}
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, _ Fact) (Result, error) {
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ('applied')`)
		return Result{}, err
	})
	envelope := feed.renumbered(t, capturedIssueUpdatedEnvelope(t), 1)
	consumer := dispatchConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, handler)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", envelope)
	waitDelivered(t, stream, consumer)
	testwait.Eventually(t, "the original event was checkpointed", func() bool { return storedStreamSeq(t, pool, consumer) == 1 })
	stop()
	config := stream.CachedInfo().Config
	if err := js.DeleteStream(ctx, config.Name); err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", envelope)
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	// OpenConsumers records the new epoch before it creates the durable, so the epoch is there now.
	var epoch, start int64
	var reason string
	if err := pool.QueryRow(ctx, `select epoch, start_seq, coalesce(gap_reason, 'none') from intake_epochs where consumer = $1 order by epoch desc limit 1`,
		consumer).Scan(&epoch, &start, &reason); err != nil {
		t.Fatal(err)
	}
	if epoch != 2 || start != 1 || reason != "stream restored" {
		t.Fatalf("the epoch after the stream was made again = %d starting at %d with gap %q, want epoch 2 at the new stream's first message (1) with a stream-restored gap",
			epoch, start, reason)
	}
	defer runConsumers(t, consumers, handler)()
	waitDelivered(t, stream, consumer)
	testwait.Eventually(t, "the restored-stream gap was repaired", func() bool {
		var resolved bool
		err := pool.QueryRow(ctx, `select gap_resolved_at is not null from intake_epochs where consumer = $1 and epoch = 2`, consumer).Scan(&resolved)
		return err == nil && resolved
	})
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("handler ran %d times after the republish, want once", got)
	}
	if got := logReads.Load(); got == 0 {
		t.Fatal("restored stream gap resolved without a repair read")
	}
}

func TestAStreamRestoreDoesNotCarryOldPrefixLag(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers := openIntake(t, js, pool, spec)
	t.Cleanup(consumers.Close)
	d := consumers.durables[wakeDurable]
	message := publishWakes(t, js, 1)[0]
	now := spec.Clock.Now()
	oldStream := d.progress.unfinished.streamCreated()
	d.progress.unfinished.deliver(oldStream, message, now.Add(-time.Minute))
	d.progress.unfinished.apply()
	if lag := consumers.PrefixLag(ctx, now)[d.name]; lag != 60 {
		t.Fatalf("prefix lag before the restore = %v, want 60", lag)
	}
	if err := stream.DeleteConsumer(ctx, d.name); err != nil {
		t.Fatal(err)
	}
	if err := consumers.remakeConsumer(ctx, d); err != nil {
		t.Fatal(err)
	}
	if lag := consumers.PrefixLag(ctx, now)[d.name]; lag != 60 {
		t.Errorf("prefix lag for a replacement on the same stream = %v, want 60", lag)
	}
	config := stream.CachedInfo().Config
	if err := js.DeleteStream(ctx, config.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, config); err != nil {
		t.Fatal(err)
	}
	if err := consumers.remakeConsumer(ctx, d); err != nil {
		t.Fatal(err)
	}
	// A callback from the first stream can still return while the replacement is opening.
	d.progress.unfinished.deliver(oldStream, message, now.Add(-time.Minute))
	if lag := consumers.PrefixLag(ctx, now)[d.name]; lag != 0 {
		t.Fatalf("prefix lag of the empty replacement stream = %v, want 0", lag)
	}
	if applied := consumers.TakeApplied()[d.name]; applied != 1 {
		t.Fatalf("applied facts across the remakes = %d, want 1", applied)
	}
}
