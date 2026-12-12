package intake

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The Dispatch durable is missing, and the open that would create it again fails after its epoch
// was written: the stream's consumer limit is full. Retention then takes the start that epoch
// recorded. The retry reads the stream again, so it records the range retention took and re-reads
// it: every event applies once.
func TestAFailedCreateIsCheckedAgainstTheStreamBeforeItsRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	createWrites(t, pool)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, MaxConsumers: 3})
	h := newDispatchHistory(t)
	spec := windowSpec(h)
	spec.ReadDispatchLog = h.log
	name := dispatchConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, seqWrites())
	for id := int64(1); id <= 3; id++ {
		h.publish(js, id, "CAPTURE-3")
	}
	waitDelivered(t, stream, name)
	testwait.Eventually(t, "the checkpoint at event 3", func() bool { return storedStreamSeq(t, pool, name) == 3 })
	stop()
	if err := stream.DeleteConsumer(ctx, name); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: "squatter", AckPolicy: jetstream.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenConsumers(ctx, js, pool, spec); err == nil {
		t.Fatal("OpenConsumers created the Dispatch durable with the stream's consumer limit full")
	}
	if err := stream.DeleteConsumer(ctx, "squatter"); err != nil {
		t.Fatal(err)
	}
	var last *jetstream.PubAck
	for id := int64(4); id <= 9; id++ {
		last = h.publish(js, id, "CAPTURE-3")
	}
	if err := stream.Purge(ctx, jetstream.WithPurgeSequence(last.Sequence)); err != nil {
		t.Fatal(err)
	}
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer runConsumers(t, consumers, seqWrites())()
	testwait.Eventually(t, "the gap resolved", func() bool { return openGaps(t, pool, name) == 0 })
	waitDelivered(t, stream, name)
	if got := sortedWrites(t, pool); !slices.Equal(got, numbers(1, 9)) {
		t.Fatalf("applied %v, want each of events 1 to 9 once: the retry must record the range retention took after the failed create", got)
	}
}
