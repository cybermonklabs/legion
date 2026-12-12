package intake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestARecreatedConsumerSkipsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.NakDelay = time.Second
	spec.CheckpointEvery = 100 * time.Millisecond
	// pr-6 fails until the test releases it, so the checkpoint stays below it however slow the
	// run is: the production bound (defaultGiveUpAfter, an hour) gives it up only after the test.
	var failed, released atomic.Bool
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		opened, ok := fact.(PullRequestOpened)
		if !ok {
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		if opened.Number == 6 && !released.Load() {
			failed.Store(true)
			return Result{}, errors.New("deliberate failure until the test releases pr-6")
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, fmt.Sprintf("pr-%d", opened.Number))
		return Result{}, err
	})
	stop := startConsume(t, js, spec, pool, handler)
	for number := 1; number <= 10; number++ {
		publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", number), pullRequestOpenedEnvelope(t, number))
	}
	consumer := githubConsumerName(spec.Project)
	testwait.Eventually(t, "later events applied and a checkpoint pass completed", func() bool {
		if !failed.Load() || len(writeHandlers(t, pool)) != 9 {
			return false
		}
		var seq int64
		err := pool.QueryRow(ctx, `select checkpoint_seq from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&seq)
		if err != nil || seq < 5 {
			return false
		}
		item, err := stream.Consumer(ctx, consumer)
		return err == nil && item.CachedInfo().AckFloor.Stream == 5
	})
	stop()
	if err := stream.DeleteConsumer(ctx, consumer); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}
	released.Store(true)
	publish(t, js, "notifications.github.sjawhar.legion.pr.11", pullRequestOpenedEnvelope(t, 11))
	defer startConsume(t, js, spec, pool, handler)()
	waitDelivered(t, stream, consumer)
	got := writeHandlers(t, pool)
	slices.Sort(got)
	want := []string{"pr-1", "pr-10", "pr-11", "pr-2", "pr-3", "pr-4", "pr-5", "pr-6", "pr-7", "pr-8", "pr-9"}
	if !slices.Equal(got, want) {
		t.Fatalf("applied %v, want each event once: %v", got, want)
	}
	var start int64
	if err := pool.QueryRow(ctx, `select start_seq from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&start); err != nil {
		t.Fatalf("read the new epoch: %v", err)
	}
	if start != 6 {
		t.Fatalf("new epoch starts at %d, want 6", start)
	}
	// The durable JetStream holds is what is delivered from, not the epoch row.
	durable, err := stream.Consumer(ctx, consumer)
	if err != nil {
		t.Fatalf("read the new durable: %v", err)
	}
	if config := durable.CachedInfo().Config; config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || config.OptStartSeq != 6 {
		t.Fatalf("the new durable starts by %v at stream sequence %d, want by start sequence at 6", config.DeliverPolicy, config.OptStartSeq)
	}
}
