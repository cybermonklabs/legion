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
	var failed atomic.Bool
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		opened, ok := fact.(PullRequestOpened)
		if !ok {
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		if opened.Number == 6 && failed.CompareAndSwap(false, true) {
			return Result{}, errors.New("deliberate first delivery failure")
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, fmt.Sprintf("pr-%d", opened.Number))
		return Result{}, err
	})
	stop := startConsume(t, js, spec, pool, handler)
	for number := 1; number <= 10; number++ {
		publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", number), pullRequestOpenedEnvelope(t, number))
	}
	consumer := githubConsumerName(spec.Project)
	testwait.Eventually(t, "later events applied and the checkpoint stopped before the failed event", func() bool {
		if !failed.Load() || len(writeHandlers(t, pool)) != 9 {
			return false
		}
		var seq int64
		err := pool.QueryRow(ctx, `select checkpoint_seq from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&seq)
		return err == nil && seq == 5
	})
	stop()
	if err := stream.DeleteConsumer(ctx, consumer); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}
	publish(t, js, "notifications.github.sjawhar.legion.pr.11", pullRequestOpenedEnvelope(t, 11))
	defer startConsume(t, js, spec, pool, handler)()
	waitDelivered(t, stream, consumer)
	testwait.Eventually(t, "all eleven events applied", func() bool { return len(writeHandlers(t, pool)) == 11 })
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
}
