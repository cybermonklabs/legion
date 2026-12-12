package intake

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func testGitHubRetentionExpiry(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	config := stream.CachedInfo().Config
	config.MaxAge, config.Duplicates = 2*time.Second, time.Second
	stream, err := js.UpdateStream(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	spec := consumerSpec(&lockedBuffer{})
	spec.CheckpointEvery = 100 * time.Millisecond
	consumer := githubConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, factMarks())
	publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	waitDelivered(t, stream, consumer)
	testwait.Eventually(t, "the GitHub prefix was checkpointed", func() bool { return storedStreamSeq(t, pool, consumer) == 1 })
	stop()
	if err := stream.DeleteConsumer(ctx, consumer); err != nil {
		t.Fatal(err)
	}
	for n := 2; n <= 3; n++ {
		publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", n), pullRequestOpenedEnvelope(t, n))
	}
	testwait.Eventually(t, "the old GitHub messages expired by MaxAge", func() bool {
		info, err := stream.Info(ctx)
		return err == nil && info.State.Msgs == 0 && info.State.FirstSeq >= 4
	})
	publish(t, js, "notifications.github.sjawhar.legion.pr.4", pullRequestOpenedEnvelope(t, 4))
	var calls atomic.Int32
	spec.RepairGitHub = func(context.Context) (string, error) { calls.Add(1); return "", nil }
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, factMarks())()
	testwait.Eventually(t, "the GitHub coverage gap resolved", func() bool {
		var resolved bool
		err := pool.QueryRow(ctx, `select gap_resolved_at is not null from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&resolved)
		return err == nil && resolved
	})
	if got := calls.Load(); got != 1 {
		t.Fatalf("GitHub repair calls = %d, want one", got)
	}
}

// An idle filtered consumer still cannot lift a fence while its coverage gap is open.
func testGapBlocksIdleFence(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	feed := capturedFeed(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.ReadDispatchEvent = feed.read
	spec.CheckpointEvery = 100 * time.Millisecond
	handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, nil })
	consumer := dispatchConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, handler)
	subject := "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	for n := 1; n <= 3; n++ {
		publish(t, js, subject, feed.renumbered(t, capturedIssueUpdatedEnvelope(t), int64(n)))
	}
	waitDelivered(t, stream, consumer)
	testwait.Eventually(t, "the first three events were checkpointed", func() bool { return storedStreamSeq(t, pool, consumer) == 3 })
	stop()
	if err := stream.DeleteConsumer(ctx, consumer); err != nil {
		t.Fatal(err)
	}
	for n := 4; n <= 8; n++ {
		publish(t, js, subject, feed.renumbered(t, capturedIssueUpdatedEnvelope(t), int64(n)))
	}
	publish(t, js, "notifications.unrelated.last", []byte(`{}`))
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(9)); err != nil {
		t.Fatal(err)
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	position, err := consumers.DispatchPosition(ctx)
	if err != nil || !position.Idle || !position.Gap || position.Reached(9) {
		t.Fatalf("idle position=%+v err=%v; want an idle unresolved gap and Reached(9)=false", position, err)
	}
}

func testWakeRetentionGap(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	if _, err := OpenConsumers(ctx, js, pool, spec); err != nil {
		t.Fatal(err)
	}
	consumer := wakeConsumerName(spec.Project)
	if err := stream.DeleteConsumer(ctx, consumer); err != nil {
		t.Fatal(err)
	}
	for n := range 9 {
		publish(t, js, fmt.Sprintf("notifications.unrelated.%d", n), []byte(`{}`))
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(9)); err != nil {
		t.Fatal(err)
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers)()
	testwait.Eventually(t, "the wake coverage gap resolved", func() bool {
		var resolved bool
		err := pool.QueryRow(ctx, `select gap_resolved_at is not null from intake_epochs where consumer = $1 order by epoch desc limit 1`, consumer).Scan(&resolved)
		return err == nil && resolved
	})
	if !strings.Contains(logs.String(), "listener wake reports in a lost stream range cannot be re-read") {
		t.Fatalf("no wake-gap warning: %s", logs.String())
	}
}
