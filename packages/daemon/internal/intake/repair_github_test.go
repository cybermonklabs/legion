package intake

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A failed GitHub coverage read cannot resolve a gap; its next successful read can.
func TestGitHubRepairFailureKeepsGapOpenUntilSuccessfulRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.CheckpointEvery = 100 * time.Millisecond
	spec.NakDelay = 100 * time.Millisecond
	consumer := githubConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, factMarks())
	publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	waitDelivered(t, stream, consumer)
	testwait.Eventually(t, "the first GitHub message was checkpointed", func() bool {
		var seq int64
		err := pool.QueryRow(ctx, `select checkpoint_seq from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&seq)
		return err == nil && seq == 1
	})
	stop()
	if err := stream.DeleteConsumer(ctx, consumer); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}
	for n := 2; n <= 9; n++ {
		publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", n), pullRequestOpenedEnvelope(t, n))
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(9)); err != nil {
		t.Fatalf("purge the lost messages: %v", err)
	}
	var calls atomic.Int32
	retryEntered, release := make(chan struct{}), make(chan struct{})
	var entered, released sync.Once
	spec.RepairGitHub = func(ctx context.Context) (string, error) {
		if calls.Add(1) == 1 {
			return "", errors.New("the first GitHub read failed")
		}
		entered.Do(func() { close(retryEntered) })
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-release:
			return "", nil
		}
	}
	consumers, err := OpenConsumers(ctx, js, countedFixturePool(pool), spec)
	if err != nil {
		t.Fatalf("reopen consumers: %v", err)
	}
	defer runConsumers(t, consumers, factMarks())()
	defer released.Do(func() { close(release) })
	select {
	case <-retryEntered:
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatal("the failed GitHub repair was not retried")
	}
	var unresolved bool
	if err := pool.QueryRow(ctx, `select gap_resolved_at is null from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&unresolved); err != nil {
		t.Fatalf("read the coverage gap: %v", err)
	}
	if !unresolved {
		t.Fatal("the gap resolved before the retry succeeded")
	}
	released.Do(func() { close(release) })
	testwait.Eventually(t, "the successful retry resolved the GitHub gap", func() bool {
		err := pool.QueryRow(ctx, `select gap_resolved_at is not null from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&unresolved)
		return err == nil && unresolved
	})
}
