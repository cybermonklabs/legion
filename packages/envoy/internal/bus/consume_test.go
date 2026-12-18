//go:build natslive

// The subscriber rows of the durable pull (consume.go) that consume_live_test.go does not hold,
// against the in-process nats-server v2.15.1 packages/envoy/go.mod links. The file shares that
// file's queue and durable helpers, so it sits behind the same natslive tag, and the envoy-go CI job
// runs its tests in the container-backed NATS matrix step (.github/scripts/go-tagged-tests.sh).

package bus

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// durableInfo is the durable durableName of stream as the server holds it now.
func durableInfo(t *testing.T, js jetstream.JetStream, stream string) *jetstream.ConsumerInfo {
	t.Helper()
	durable, err := js.Consumer(testwait.Context(t), stream, durableName)
	if err != nil {
		t.Fatalf("open the durable %s of %s: %v", durableName, stream, err)
	}
	info, err := durable.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the durable %s of %s: %v", durableName, stream, err)
	}
	return info
}

// While the handler runs, the durable's acknowledgement floor stays below the message and the
// message stays pending; once the handler answers Done, the floor passes it.
func TestConsumeAcknowledgesOnlyAfterTheHandlerReturnsDone(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_ACK_AFTER"
	client, js := durableQueue(t, stream, time.Hour)
	running := make(chan struct{})
	finish := make(chan struct{})
	consume(t, client, stream, func(context.Context, Delivery) Outcome {
		close(running)
		<-finish
		return Done()
	})
	seq := storeMessage(t, js, stream+".work", nil, "work")
	testwait.Receive(t, "the handler to run", running)

	if info := durableInfo(t, js, stream); info.AckFloor.Stream >= seq || info.NumAckPending != 1 {
		t.Fatalf("while the handler runs the durable's ack floor is %d with %d pending, want below %d with the message pending", info.AckFloor.Stream, info.NumAckPending, seq)
	}
	close(finish)
	testwait.Until(t, "the durable's ack floor to pass the message once the handler answered Done", func() (uint64, bool) {
		floor := durableInfo(t, js, stream).AckFloor.Stream
		return floor, floor >= seq
	})
}

// A handler's Retry with a delay has the durable deliver the message again once that delay has
// passed and not before, although the durable's acknowledgement wait is an hour.
func TestConsumeRetriesAfterTheHandlersDelay(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_RETRY_DELAY"
	const delay = 2 * time.Second
	client, js := durableQueue(t, stream, time.Hour)
	answered := make(chan time.Time, 1)
	again := make(chan Delivery, 1)
	consume(t, client, stream, func(_ context.Context, delivery Delivery) Outcome {
		if delivery.Count == 1 {
			answered <- time.Now()
			return Retry(delay)
		}
		again <- delivery
		return Done()
	})
	seq := storeMessage(t, js, stream+".later", nil, "later")
	retried := testwait.Receive(t, "the handler's Retry of the first delivery", answered)

	delivery := testwait.Receive(t, "the delivery after the handler's delay", again)
	// The server's own clock times the delay from the nak, which follows the handler's answer, so a
	// redelivery that honours the delay comes at least that long after; the margin is the timer
	// resolution of the server's redelivery queue.
	if elapsed := time.Since(retried); elapsed < delay-50*time.Millisecond {
		t.Errorf("the message came again %s after the handler's Retry(%s), want no sooner than the delay", elapsed, delay)
	}
	if delivery.Message.Sequence != seq || delivery.Count != 2 {
		t.Errorf("the handler was handed %d with the count %d, want %d with the count 2", delivery.Message.Sequence, delivery.Count, seq)
	}
}

// A handler's Poison terminates the message: past three of the durable's acknowledgement waits the
// handler has not been handed it again, the durable holds nothing pending or redelivered, and its
// floor has passed the message.
func TestConsumeTerminatesAPoisonDelivery(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_POISON"
	const ackWait = time.Second
	client, js := durableQueue(t, stream, ackWait)
	calls := make(chan Delivery, 4)
	consume(t, client, stream, func(_ context.Context, delivery Delivery) Outcome {
		calls <- delivery
		return Poison("not a request")
	})
	seq := storeMessage(t, js, stream+".poison", nil, "poison")
	testwait.Receive(t, "the handler's call for the message", calls)

	testwait.Quiet(t, "a second handler call for the poisoned message", calls, 3*ackWait,
		"a message the durable never delivers again leaves nothing to wait on; one it holds unacknowledged it delivers again after each acknowledgement wait")
	if info := durableInfo(t, js, stream); info.NumAckPending != 0 || info.NumRedelivered != 0 || info.AckFloor.Stream < seq {
		t.Errorf("after the Poison the durable holds %d pending and %d redelivered with its floor at %d, want none, none and %d", info.NumAckPending, info.NumRedelivered, info.AckFloor.Stream, seq)
	}
}

// Consume binds the durable as the service made it and leaves it so: its configuration after a
// consumption handled a message and stopped is the one it had before, and a durable the stream
// does not hold is ErrNoConsumer and stays absent.
func TestConsumeNeverCreatesOrChangesADurable(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_DURABLE_KEPT"
	client, js := durableQueue(t, stream, time.Hour)
	before := durableInfo(t, js, stream).Config
	handled := make(chan struct{}, 1)
	consumption := consume(t, client, stream, func(context.Context, Delivery) Outcome {
		handled <- struct{}{}
		return Done()
	})
	storeMessage(t, js, stream+".work", nil, "work")
	testwait.Receive(t, "the handler's call", handled)
	testwait.Returns(t, "the consumption to stop", func() { _ = consumption.Stop() })

	if after := durableInfo(t, js, stream).Config; !reflect.DeepEqual(after, before) {
		t.Errorf("the durable's configuration after the consumption = %+v, want it as the service made it, %+v", after, before)
	}
	const absent = "absent"
	consumption, err := client.Consume(testwait.Context(t), stream, absent, func(context.Context, Delivery) Outcome { return Done() })
	if !errors.Is(err, ErrNoConsumer) {
		if consumption != nil {
			_ = consumption.Stop()
		}
		t.Errorf("Consume of a durable the stream does not hold = %v, want ErrNoConsumer", err)
	}
	if _, err := js.Consumer(testwait.Context(t), stream, absent); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Errorf("the stream's read of the durable %s after Consume = %v, want none created", absent, err)
	}
}
