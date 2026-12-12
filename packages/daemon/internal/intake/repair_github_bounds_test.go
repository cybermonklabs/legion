package intake

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The red run's form of TestAGitHubRepairThatKeepsFailingBacksOffAndGivesUpWithARecord, written
// against the repair hook this head has (func(context.Context) error): a GitHub repair whose start
// read keeps failing waits retryDelay before each next try and is given up at the bound.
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
	spec.RepairGitHub = func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, time.Now())
		return errors.New("GitHub answered GET /repos/acme/widgets/pulls/10 with 502")
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, factMarks())()
	testwait.Eventually(t, "three tries of the GitHub repair", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(calls) >= 3
	})
	mu.Lock()
	tries := append([]time.Time(nil), calls[:3]...)
	mu.Unlock()
	for i := 1; i < len(tries); i++ {
		want, _ := retryDelay(uint64(i), spec, nil)
		if waited := tries[i].Sub(tries[i-1]); waited < want {
			t.Fatalf("try %d came %v after the one before, want at least retryDelay(%d) = %v", i+1, waited, i, want)
		}
	}
	testwait.WithinPolling(t, testwait.Bounded(t, 30*time.Second, 5*time.Second), 50*time.Millisecond, "the GitHub gap given up",
		func() bool { return openGaps(t, pool, name) == 0 })
}
