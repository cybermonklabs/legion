package intake

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The Dispatch durable is missing, and the open that would create it again fails after its epoch
// was written: the stream's consumer limit is full. Retention then takes the start that epoch
// recorded. The retry reads the stream again, so it records the range retention took and re-reads
// it: every event applies once.
func TestAFailedCreateIsCheckedAgainstTheStreamBeforeItsRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newLossRigOn(t, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, MaxConsumers: 3})
	r.checkpoint(t, r.name, seqWrites(), func() uint64 { return r.publishEvents(t, "CAPTURE-3", 1, 3).Sequence })
	if err := r.stream.DeleteConsumer(ctx, r.name); err != nil {
		t.Fatal(err)
	}
	if _, err := r.stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: "squatter", AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenConsumers(ctx, r.js, testpg.ForProject(r.pool), r.spec); err == nil {
		t.Fatal("OpenConsumers created the Dispatch durable with the stream's consumer limit full")
	}
	if err := r.stream.DeleteConsumer(ctx, "squatter"); err != nil {
		t.Fatal(err)
	}
	last := r.publishEvents(t, "CAPTURE-3", 4, 9)
	if err := r.stream.Purge(ctx, jetstream.WithPurgeSequence(last.Sequence)); err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, r.open(t), seqWrites())()
	testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, r.pool, r.name) == 0 })
	waitDelivered(t, r.stream, r.name)
	if got := sortedWrites(t, r.pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want each of events 1 to 9 once: the retry must record the range retention took after the failed create", got)
	}
}
