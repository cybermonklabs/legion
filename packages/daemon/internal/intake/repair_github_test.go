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

	"github.com/sjawhar/legion/daemon/internal/testpg"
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
	for n := 2; n <= 8; n++ {
		publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", n), pullRequestOpenedEnvelope(t, n))
	}
	atLoss, err := stream.Info(ctx)
	if err != nil || atLoss.State.LastSeq != 8 {
		t.Fatalf("read the stream before its successor: %+v, %v; want sequence 8", atLoss, err)
	}
	// Sequence 9 is the first retained GitHub message. Against sequence 8, the
	// missing interval, not the retained backlog, must keep catch-up false.
	target := GitHubCatchUpTarget{StreamCreated: atLoss.Created, Through: 8}
	publish(t, js, "notifications.github.sjawhar.legion.pr.9", pullRequestOpenedEnvelope(t, 9))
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
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("reopen consumers: %v", err)
	}
	caughtUp, err := consumers.GitHubCaughtUp(ctx, target)
	if err != nil || caughtUp.CaughtUp {
		t.Fatalf("GitHub catch-up across an unresolved gap with only a later message waiting = %+v, %v; want not caught up", caughtUp, err)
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
	// Hold the resolution write after the callback returns. This tests the fetch
	// gate at the commit boundary, not merely while a repair callback is running.
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	var pid int32
	if err := lock.QueryRow(ctx, `select pg_backend_pid() from intake_epochs
		where consumer = $1 and gap_resolved_at is null and gap_from is not null for update`, consumer).Scan(&pid); err != nil {
		t.Fatalf("lock the unresolved GitHub coverage gap: %v", err)
	}
	released.Do(func() { close(release) })
	testwait.Eventually(t, "the GitHub gap resolution is blocked on its row lock", func() bool {
		var blocked bool
		err := pool.QueryRow(ctx, `select exists (
			select 1 from pg_stat_activity where datname = current_database()
			and query like '%gap_resolved_at%' and $1::int = any(pg_blocking_pids(pid))
		)`, pid).Scan(&blocked)
		return err == nil && blocked
	})
	if testwait.Holds(time.Second, testwait.Poll, func() bool {
		durable, err := stream.Consumer(ctx, consumer)
		if err != nil {
			t.Fatalf("read the GitHub consumer while the resolution cannot commit: %v", err)
		}
		return durable.CachedInfo().Delivered.Stream >= 9
	}) {
		t.Fatal("the GitHub consumer fetched sequence 9 before the gap resolution committed")
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatalf("let the GitHub coverage gap resolve: %v", err)
	}
	testwait.Eventually(t, "the successful retry resolved the GitHub gap", func() bool {
		err := pool.QueryRow(ctx, `select gap_resolved_at is not null from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&unresolved)
		return err == nil && unresolved
	})
	testwait.Eventually(t, "the GitHub consumer fetched sequence 9 after the resolution committed", func() bool {
		durable, err := stream.Consumer(ctx, consumer)
		return err == nil && durable.CachedInfo().AckFloor.Stream >= 9
	})
	caughtUp, err = consumers.GitHubCaughtUp(ctx, target)
	if err != nil || !caughtUp.CaughtUp {
		t.Fatalf("GitHub catch-up after gap resolution and delivery = %+v, %v; want caught up", caughtUp, err)
	}
}

// An idle consumer of a replacement stream answers for none of the old stream.
func TestGitHubCatchUpRejectsAnIdleReplacementStream(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := newLossRig(t)
	consumers := r.open(t)
	publish(t, r.js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	target, err := consumers.GitHubTarget(ctx)
	if err != nil || target.Through != 1 {
		t.Fatalf("read the original GitHub target at sequence 1: %+v, %v", target, err)
	}
	read, err := consumers.GitHubCaughtUp(ctx, target)
	if err != nil || read.CaughtUp {
		t.Fatalf("GitHub catch-up with sequence 1 still waiting = %+v, %v; want not caught up", read, err)
	}
	config := r.stream.CachedInfo().Config
	durable, err := r.stream.Consumer(ctx, githubConsumerName(r.spec.Project))
	if err != nil {
		t.Fatal(err)
	}
	batch, err := durable.Fetch(1, jetstream.FetchMaxWait(10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	acked := 0
	for msg := range batch.Messages() {
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
		acked++
	}
	if acked != 1 {
		t.Fatalf("the original consumer acknowledged %d messages, want 1", acked)
	}
	read, err = consumers.GitHubCaughtUp(ctx, target)
	if err != nil || !read.CaughtUp {
		t.Fatalf("catch-up on the original stream = %+v, %v; want caught up", read, err)
	}

	// Keep the position read on the old stream, then replace the stream before the independent
	// STREAM.INFO used to confirm a positive answer. The replacement reuses the same sequence.
	consumerConfig := durable.CachedInfo().Config
	swapped := false
	consumers.js = beforeGitHubStreamRead{JetStream: r.js, before: func() {
		if swapped {
			return
		}
		swapped = true
		if err := r.js.DeleteStream(ctx, config.Name); err != nil {
			t.Fatal(err)
		}
		replacement, err := r.js.CreateStream(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		idle, err := replacement.CreateConsumer(ctx, consumerConfig)
		if err != nil {
			t.Fatal(err)
		}
		reused := publish(t, r.js, "notifications.unrelated.reused", []byte(`{}`))
		if reused.Sequence != target.Through {
			t.Fatalf("the idle replacement must reuse the target's number: got %d, want %d", reused.Sequence, target.Through)
		}
		info := idle.CachedInfo()
		if replacement.CachedInfo().Created.Equal(target.StreamCreated) || info.NumPending != 0 || info.NumAckPending != 0 {
			t.Fatalf("need a new, idle consumer on a different stream incarnation: %+v, %+v", replacement.CachedInfo(), info)
		}
	}}
	read, err = consumers.GitHubCaughtUp(ctx, target)
	if err != nil || read.CaughtUp || !swapped {
		t.Fatalf("catch-up through the old stream's target on an idle replacement = %+v, %v; want not caught up", read, err)
	}
}

type beforeGitHubStreamRead struct {
	jetstream.JetStream
	before func()
}

func (j beforeGitHubStreamRead) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	j.before()
	return j.JetStream.Stream(ctx, name)
}
