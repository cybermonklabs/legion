package intake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A GitHub repair whose start read keeps failing waits the delay a failed message waits before each
// next try (retryDelay, doubling from NakDelay), not a flat NakDelay, and is given up at the bound
// a failed message is given up at: the gap resolves with a record of the give-up and no further try
// is made.
func TestAGitHubRepairThatKeepsFailingBacksOffAndGivesUpWithARecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.CheckpointEvery = 100 * time.Millisecond
	spec.NakDelay, spec.NakDelayCap = 200*time.Millisecond, 10*time.Second
	spec.GiveUpDeliveries, spec.GiveUpAfter = 3, time.Nanosecond
	spec.AckWait = time.Minute
	name := githubConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, factMarks())
	for n := 1; n <= 3; n++ {
		publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", n), pullRequestOpenedEnvelope(t, n))
	}
	waitDelivered(t, stream, name)
	testwait.Eventually(t, "the checkpoint at the third pull request", func() bool { return storedStreamSeq(t, pool, name) == 3 })
	stop()
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	var last *jetstream.PubAck
	for n := 4; n <= 9; n++ {
		last = publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", n), pullRequestOpenedEnvelope(t, n))
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(last.Sequence)); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []time.Time
	spec.RepairGitHub = func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, time.Now())
		return "", errors.New("GitHub answered GET /repos/acme/widgets/pulls/10 with 502")
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, factMarks())()
	testwait.Eventually(t, "the GitHub gap given up", func() bool { return openGaps(t, pool, name) == 0 })
	mu.Lock()
	tries := append([]time.Time(nil), calls...)
	mu.Unlock()
	if len(tries) != spec.GiveUpDeliveries {
		t.Fatalf("the GitHub repair was tried %d times, want the give-up bound, %d", len(tries), spec.GiveUpDeliveries)
	}
	for i := 1; i < len(tries); i++ {
		want, _ := retryDelay(uint64(i), spec, nil)
		if waited := tries[i].Sub(tries[i-1]); waited < want {
			t.Fatalf("try %d came %v after the one before, want at least retryDelay(%d) = %v", i+1, waited, i, want)
		}
	}
	var note string
	if err := pool.QueryRow(ctx, `select coalesce(gap_note, '') from intake_epochs where consumer = $1 order by epoch desc limit 1`, name).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note, "gave up") || !strings.Contains(note, "502") {
		t.Fatalf("the given-up gap's note = %q, want it to say the repair gave up and why", note)
	}
}

// A GitHub repair that finds pull requests GitHub answers 404 or 410 for counts them as covered:
// nothing is left to read of a pull request GitHub no longer has. The gap resolves at the first
// try, and its record names what was not found.
func TestAGitHubRepairCountsMissingPullRequestsAsCoveredWithARecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.CheckpointEvery = 100 * time.Millisecond
	spec.AckWait = time.Minute
	name := githubConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, factMarks())
	publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	waitDelivered(t, stream, name)
	testwait.Eventually(t, "the checkpoint at the first pull request", func() bool { return storedStreamSeq(t, pool, name) == 1 })
	stop()
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	var last *jetstream.PubAck
	for n := 2; n <= 4; n++ {
		last = publish(t, js, fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", n), pullRequestOpenedEnvelope(t, n))
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(last.Sequence)); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	tries := 0
	spec.RepairGitHub = func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		tries++
		return "covered: INFRA-3530's pull request oh-my-pi#10 answered 404", nil
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, factMarks())()
	testwait.Eventually(t, "the GitHub gap resolved", func() bool { return openGaps(t, pool, name) == 0 })
	var note string
	if err := pool.QueryRow(ctx, `select coalesce(gap_note, '') from intake_epochs where consumer = $1 order by epoch desc limit 1`, name).Scan(&note); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if tries != 1 || !strings.Contains(note, "oh-my-pi#10") {
		t.Fatalf("the repair was tried %d times and recorded %q, want one try whose record names the missing pull request", tries, note)
	}
}
