//go:build natslive

// The durable pull a client runs a handler over (consume.go), against the in-process nats-server
// v2.15.1 packages/envoy/go.mod links. The catch-up service consumes its work queue this way, and
// Verification checks of that service rely on it, so the file sits behind the natslive tag, and the
// envoy-go CI job runs the tests that tag adds to this package, their names read off the source by
// .github/scripts/go-tagged-tests.sh (.github/workflows/ci-job-envoy-go.yaml, "Test the
// container-backed NATS matrix (natslive)").
//
// Each row reads what the consumption sent the server off the server itself: a subscription of a
// connection of the test's own to the durable's acknowledgement subjects ($JS.ACK.<stream>.<durable>.>)
// receives every acknowledgement, nak, termination and in-progress the client publishes there, as
// the durable does, and the durable's own state says what it delivered and holds acknowledged.

package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// durableName is the pull durable every row's queue holds.
const durableName = "worker"

// durableQueue creates the stream named name over name.> in the test's own account of the shared
// server, and the pull durable durableName on it, with explicit acknowledgement, unlimited delivery
// and ackWait, and answers a client of that account and a JetStream handle on a connection of the
// test's own.
func durableQueue(t *testing.T, name string, ackWait time.Duration) (*Client, jetstream.JetStream) {
	t.Helper()
	client, js := streamOn(t, testnats.URL(t), jetstream.StreamConfig{Name: name, Subjects: []string{name + ".>"}, Storage: jetstream.MemoryStorage})
	createDurable(t, js, name, ackWait)
	return client, js
}

// createDurable creates the pull durable durableName on stream with explicit acknowledgement,
// unlimited delivery and ackWait.
func createDurable(t *testing.T, js jetstream.JetStream, stream string, ackWait time.Duration) {
	t.Helper()
	config := jetstream.ConsumerConfig{Durable: durableName, AckPolicy: jetstream.AckExplicitPolicy, AckWait: ackWait, MaxDeliver: -1}
	if _, err := js.CreateOrUpdateConsumer(testwait.Context(t), stream, config); err != nil {
		t.Fatalf("create the durable %s of %s: %v", durableName, stream, err)
	}
}

// watchAcks is every message published on the acknowledgement subjects of the durable durableName
// of stream, received on conn, a connection of the test's own.
func watchAcks(t *testing.T, conn *nats.Conn, stream string) <-chan *nats.Msg {
	t.Helper()
	acks := make(chan *nats.Msg, 64)
	sub, err := conn.ChanSubscribe("$JS.ACK."+stream+"."+durableName+".>", acks)
	if err != nil {
		t.Fatalf("subscribe to the durable's acknowledgements: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription to the durable's acknowledgements: %v", err)
	}
	return acks
}

// ackedSequence is the stream sequence an acknowledgement subject names:
// $JS.ACK.<stream>.<durable>.<delivered>.<stream sequence>.<delivery sequence>.<time>.<pending>.
func ackedSequence(t *testing.T, subject string) uint64 {
	t.Helper()
	tokens := strings.Split(subject, ".")
	if len(tokens) != 9 {
		t.Fatalf("the acknowledgement subject %s has %d tokens, want 9", subject, len(tokens))
	}
	seq, err := strconv.ParseUint(tokens[5], 10, 64)
	if err != nil {
		t.Fatalf("the acknowledgement subject %s names no stream sequence: %v", subject, err)
	}
	return seq
}

// consume starts client's consumption of the durable durableName of stream with handle and
// options, stopped when the test ends unless the test stopped it first.
func consume(t *testing.T, client *Client, stream string, handle func(context.Context, Delivery) Outcome, options ...ConsumeOption) *Consumption {
	t.Helper()
	consumption, err := client.Consume(testwait.Context(t), stream, durableName, handle, options...)
	if err != nil {
		t.Fatalf("consume the durable %s of %s: %v", durableName, stream, err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the consumption to stop", func() { _ = consumption.Stop() })
	})
	return consumption
}

// The consumption hands each message the durable delivers to the handler, whole, with its delivery
// count, and sends the outcome the handler answers: Done acknowledges it, Retry(0) naks it for
// redelivery at once, which the durable then delivers again with the count raised although its
// acknowledgement wait is an hour, Retry with a delay naks it with that delay, and Poison
// terminates it with its reason.
func TestConsumeSendsTheOutcomeEachHandlerAnswers(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_OUTCOMES"
	client, js := durableQueue(t, stream, time.Hour)
	acks := watchAcks(t, js.Conn(), stream)
	deliveries := make(chan Delivery, 16)
	consume(t, client, stream, func(_ context.Context, delivery Delivery) Outcome {
		deliveries <- delivery
		switch data := string(delivery.Message.Data); {
		case data == "now" && delivery.Count == 1:
			return Retry(0)
		case data == "poison":
			return Poison("not a request")
		case data == "later":
			return Retry(time.Hour)
		}
		return Done()
	})
	seqs := map[string]uint64{}
	for _, data := range []string{"done", "now", "poison", "later"} {
		seqs[data] = storeMessage(t, js, stream+"."+data, nats.Header{"Envoy-Record": {data}}, data)
	}

	want := map[uint64][]string{
		seqs["done"]:   {"+ACK"},
		seqs["now"]:    {"-NAK", "+ACK"},
		seqs["poison"]: {"+TERM not a request"},
		seqs["later"]:  {fmt.Sprintf(`-NAK {"delay": %d}`, time.Hour.Nanoseconds())},
	}
	sent := map[uint64][]string{}
	for range 5 {
		ack := testwait.Receive(t, "the outcome the consumption sends for each delivery", acks)
		seq := ackedSequence(t, ack.Subject)
		sent[seq] = append(sent[seq], string(ack.Data))
	}
	for seq, outcomes := range want {
		if got := sent[seq]; fmt.Sprint(got) != fmt.Sprint(outcomes) {
			t.Errorf("the consumption sent %q for the message at %d, want %q", got, seq, outcomes)
		}
	}

	byData := map[string][]Delivery{}
	for range 5 {
		delivery := testwait.Receive(t, "each delivery the handler is handed", deliveries)
		byData[string(delivery.Message.Data)] = append(byData[string(delivery.Message.Data)], delivery)
	}
	for data, seq := range seqs {
		handed := byData[data]
		if len(handed) == 0 {
			t.Errorf("the handler was never handed %q", data)
			continue
		}
		first := handed[0].Message
		if first.Subject != stream+"."+data || first.Sequence != seq || first.Header["Envoy-Record"][0] != data || first.Time.IsZero() || handed[0].Count != 1 {
			t.Errorf("the handler was first handed %+v (count %d), want %s.%s at %d with its header, its stored time and the count 1", first, handed[0].Count, stream, data, seq)
		}
	}
	if now := byData["now"]; len(now) != 2 || now[1].Count != 2 || now[1].Message.Sequence != seqs["now"] {
		t.Errorf("the message naked at once was handed %+v, want it twice, the second with the count 2", now)
	}
}

// With WithSlots, the consumption pulls only once it sends a token into the slots: while another's
// token fills them it sends no pull and calls no handler, and once that token is taken it pulls
// one message, holds the token while the handler runs, and gives it back once the outcome is sent,
// so it can pull the next one with the one slot.
func TestConsumeWithSlotsPullsOnlyWithAFreeSlot(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_SLOTS"
	client, js := durableQueue(t, stream, time.Hour)
	pulls := watchSubject(t, client.Connection(), "$JS.API.CONSUMER.MSG.NEXT."+stream+"."+durableName)
	slots := make(chan struct{}, 1)
	slots <- struct{}{} // another's, as a replay holds a reader of the catch-up service's pool.
	called := make(chan Delivery, 4)
	full := make(chan bool, 4)
	consume(t, client, stream, func(_ context.Context, delivery Delivery) Outcome {
		select {
		case slots <- struct{}{}:
			<-slots
			full <- false
		default:
			full <- true
		}
		called <- delivery
		return Done()
	}, WithSlots(slots))
	storeMessage(t, js, stream+".a", nil, "a")

	testwait.Quiet(t, "a handler call while every slot is held", called, 300*time.Millisecond,
		"the consumption reports nothing of a pull it waits to make, so only a span shows it makes none")
	if sent := heldBefore(t, client.Connection(), pulls); len(sent) != 0 {
		t.Fatalf("the consumption sent %d pulls while every slot was held, want none", len(sent))
	}
	<-slots
	first := testwait.Receive(t, "the handler call once a slot is free", called)
	if string(first.Message.Data) != "a" {
		t.Errorf("the handler was handed %q, want \"a\"", first.Message.Data)
	}
	if !testwait.Receive(t, "whether the slots were full while the handler ran", full) {
		t.Errorf("a token fitted into the slots while the handler ran, want the consumption's own token there")
	}
	storeMessage(t, js, stream+".b", nil, "b")
	if second := testwait.Receive(t, "the handler call for the next message with the one slot", called); string(second.Message.Data) != "b" {
		t.Errorf("the handler was handed %q, want \"b\"", second.Message.Data)
	}
}

// Stop ends the context of the running handler, waits for the handler to return and for its
// outcome to be sent, and pulls no more: the handler's Retry(0) reaches the durable, so the next
// consumption is handed that message again at once with the count 2 although the acknowledgement
// wait is an hour, and a message stored after Stop is handed to the next consumption first, with
// the count 1, so no pull of the stopped one took it.
func TestConsumeStopWaitsForTheRunningHandlerAndSendsItsOutcome(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_STOP"
	client, js := durableQueue(t, stream, time.Hour)
	running := make(chan struct{})
	var returned atomic.Bool
	stopped := consume(t, client, stream, func(ctx context.Context, delivery Delivery) Outcome {
		close(running)
		<-ctx.Done()
		returned.Store(true)
		return Retry(0)
	})
	held := storeMessage(t, js, stream+".held", nil, "held")
	testwait.Receive(t, "the handler to run", running)

	var err error
	testwait.Returns(t, "Stop to return", func() { err = stopped.Stop() })
	if err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if !returned.Load() {
		t.Fatalf("Stop returned before the running handler did")
	}
	later := storeMessage(t, js, stream+".later", nil, "later")

	deliveries := make(chan Delivery, 4)
	consume(t, client, stream, func(_ context.Context, delivery Delivery) Outcome {
		deliveries <- delivery
		return Done()
	})
	got := map[uint64]uint64{}
	for range 2 {
		delivery := testwait.Receive(t, "the next consumption's deliveries", deliveries)
		got[delivery.Message.Sequence] = delivery.Count
	}
	if got[held] != 2 || got[later] != 1 {
		t.Errorf("the next consumption was handed counts %v, want %d delivered a second time and %d a first", got, held, later)
	}
}

// While a handler runs past a third of the durable's acknowledgement wait, the consumption tells the
// server the message is in progress, every third of that wait, and so the durable does not deliver
// it again, though the handler runs past the whole wait and a second slot would take a redelivery;
// once the handler answers Done the message is acknowledged.
func TestConsumeSendsInProgressWhileAHandlerRunsPastAThirdOfTheAckWait(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_PROGRESS"
	// Each in-progress comes a second after the last, two seconds before the durable would deliver
	// the message again, a margin no scheduling delay of a loaded runner spends.
	const ackWait = 3 * time.Second
	client, js := durableQueue(t, stream, ackWait)
	acks := watchAcks(t, js.Conn(), stream)
	release := make(chan struct{})
	started := make(chan time.Time, 1)
	var calls atomic.Int32
	consume(t, client, stream, func(_ context.Context, delivery Delivery) Outcome {
		if calls.Add(1) == 1 {
			started <- time.Now()
			<-release
		}
		return Done()
	}, WithSlots(make(chan struct{}, 2)))
	storeMessage(t, js, stream+".long", nil, "long")
	began := testwait.Receive(t, "the handler to run", started)

	for progress := range 4 {
		ack := testwait.Receive(t, "an in-progress while the handler runs", acks)
		if string(ack.Data) != "+WPI" {
			t.Fatalf("the consumption sent %q while the handler ran, want +WPI", ack.Data)
		}
		if elapsed := time.Since(began); progress == 0 && elapsed < ackWait/3-50*time.Millisecond {
			t.Errorf("the first in-progress came %s after the handler began, want a third of the acknowledgement wait, %s", elapsed, ackWait/3)
		}
	}
	if elapsed := time.Since(began); elapsed <= ackWait {
		t.Fatalf("the handler ran %s, want past the acknowledgement wait %s", elapsed, ackWait)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("the handler was called %d times while it ran past the acknowledgement wait, want once: the durable delivered the message again", n)
	}
	close(release)
	for {
		ack := testwait.Receive(t, "the acknowledgement once the handler answers Done", acks)
		if string(ack.Data) == "+ACK" {
			break
		}
		if string(ack.Data) != "+WPI" {
			t.Fatalf("the consumption sent %q, want +ACK", ack.Data)
		}
	}
}

// A durable delivers again a message whose acknowledgement it never took, here because the
// connection's grant refuses the publish of the acknowledgement: the consumption acknowledges that
// redelivery again with no handler call, at each redelivery, and once the grant takes the
// acknowledgement subjects in, the next one lands and the durable's ack floor passes the message,
// still with the one handler call.
func TestConsumeAcknowledgesAgainARedeliveryOfAnAcknowledgedMessageWithNoHandlerCall(t *testing.T) {
	t.Parallel()
	const stream = "REDELIVER"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "$JS.API.>", "_INBOX.>", stream+".>")
	admin, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect as the granted user: %v", err)
	}
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx := testwait.Context(t)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{stream + ".>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create stream %s: %v", stream, err)
	}
	createDurable(t, js, stream, time.Second)
	client := serverClient(t, grant.URL, WithEnvironment(testnats.SeedOnly(seed)))
	var calls atomic.Int32
	consume(t, client, stream, func(context.Context, Delivery) Outcome {
		calls.Add(1)
		return Done()
	})
	seq := storeMessage(t, js, stream+".a", nil, "a")
	durable, err := js.Consumer(ctx, stream, durableName)
	if err != nil {
		t.Fatalf("open the durable: %v", err)
	}

	// One at a time, the consumption pulls the third delivery only once it has sent the second's
	// outcome, so the third shows the second was handled.
	testwait.Until(t, "the durable to deliver the message a third time", func() (uint64, bool) {
		info, err := durable.Info(ctx)
		if err != nil {
			t.Fatalf("read the durable: %v", err)
		}
		return info.Delivered.Consumer, info.Delivered.Consumer >= 3
	})
	if n := calls.Load(); n != 1 {
		t.Fatalf("the handler was called %d times for one message the durable delivered three times, want once", n)
	}

	grant.Grant(t, "$JS.API.>", "_INBOX.>", stream+".>", "$JS.ACK.>")
	testwait.Until(t, "the durable's ack floor to pass the message once the grant takes acknowledgements in", func() (uint64, bool) {
		info, err := durable.Info(ctx)
		if err != nil {
			t.Fatalf("read the durable: %v", err)
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= seq
	})
	if n := calls.Load(); n != 1 {
		t.Errorf("the handler was called %d times, want once", n)
	}
}

// Consume binds an existing durable and never creates one: a durable the stream does not hold is
// ErrNoConsumer and a stream that does not exist ErrNoStream, and neither leaves a durable behind.
func TestConsumeBindsOnlyAnExistingDurable(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_BIND"
	client, js := subjectStream(t, stream, stream+".>")
	ctx := testwait.Context(t)
	handle := func(context.Context, Delivery) Outcome { return Done() }
	if consumption, err := client.Consume(ctx, stream, durableName, handle); !errors.Is(err, ErrNoConsumer) {
		if consumption != nil {
			_ = consumption.Stop()
		}
		t.Errorf("Consume of a durable the stream does not hold = %v, want ErrNoConsumer", err)
	}
	if consumption, err := client.Consume(ctx, "CONSUME_NONE", durableName, handle); !errors.Is(err, ErrNoStream) {
		if consumption != nil {
			_ = consumption.Stop()
		}
		t.Errorf("Consume of a stream that does not exist = %v, want ErrNoStream", err)
	}
	if _, err := js.Consumer(ctx, stream, durableName); !errors.Is(err, jetstream.ErrConsumerNotFound) {
		t.Errorf("the stream's read of the durable after the refusals = %v, want none created", err)
	}
}

// The consumption keeps a sequence it acknowledged only until the durable's ack floor passes it:
// once it holds as many as it keeps, it reads the floor and drops each one at or below it.
func TestConsumeDropsAcknowledgedSequencesTheAckFloorPassed(t *testing.T) {
	t.Parallel()
	const stream = "CONSUME_PRUNE"
	client, js := durableQueue(t, stream, time.Hour)
	acks := watchAcks(t, js.Conn(), stream)
	consumption := consume(t, client, stream, func(context.Context, Delivery) Outcome { return Done() },
		consumeOption(func(o *consumeOpts) { o.prunesAt = 2 }))
	for _, data := range []string{"a", "b", "c"} {
		storeMessage(t, js, stream+"."+data, nil, data)
		testwait.Receive(t, "the acknowledgement of "+data, acks)
	}
	testwait.Until(t, "the consumption to keep at most one acknowledged sequence", func() (string, bool) {
		consumption.mu.Lock()
		defer consumption.mu.Unlock()
		return fmt.Sprintf("%d kept", len(consumption.acked)), len(consumption.acked) <= 1
	})
}

// A nak is confirmed by a flush of the connection its message came on, and a flush confirms nothing
// written before that connection closed or dropped. So a nak handed to its connection fails where,
// before its flush, the connection closed and the client dialled another in its place, or nats.go
// reconnected it in place: Stop, under which the handler's Retry is sent, answers that failure. A
// flush of the client's connection as it stands at the flush answers nil in both cases.
func TestConsumeFailsANakWhoseConnectionEndedBeforeItsFlush(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stream string
		// end ends the life of conn, the connection the nak was handed to, before its flush.
		end  func(t *testing.T, client *Client, conn *nats.Conn)
		want error
	}{
		{"replaced", "CONSUME_REPLACED", func(t *testing.T, client *Client, conn *nats.Conn) {
			conn.Close()
			if err := client.ensureConnWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("replace the closed connection: %v", err)
			}
			if client.Connection() == conn {
				t.Fatal("control: the client kept the closed connection")
			}
		}, nats.ErrConnectionClosed},
		{"reconnected in place", "CONSUME_RECONNECTED", func(t *testing.T, client *Client, conn *nats.Conn) {
			reconnects := conn.Stats().Reconnects
			if err := conn.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the connection in place: %v", err)
			}
			testwait.Until(t, "the connection to reconnect in place (the last read is its status)", func() (nats.Status, bool) {
				return conn.Status(), conn.IsConnected() && conn.Stats().Reconnects > reconnects
			})
			if client.Connection() != conn {
				t.Fatal("control: the client replaced the connection nats.go reconnected in place")
			}
		}, ErrRequestLostWithConnection},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, js := durableQueue(t, row.stream, time.Hour)
			running := make(chan struct{})
			handed := make(chan struct{}, 1)
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			consumption := consume(t, client, row.stream, func(ctx context.Context, _ Delivery) Outcome {
				close(running)
				<-ctx.Done()
				return Retry(0)
			}, consumeOption(func(o *consumeOpts) {
				o.outcomeSent = func() {
					handed <- struct{}{}
					<-resume
				}
			}))
			t.Cleanup(release)
			storeMessage(t, js, row.stream+".a", nil, "a")
			testwait.Receive(t, "the handler to run", running)
			stopped := make(chan error, 1)
			go func() { stopped <- consumption.Stop() }()
			testwait.Receive(t, "the nak to be handed to its connection", handed)
			row.end(t, client, client.Connection())
			release()
			if err := testwait.Receive(t, "Stop's answer", stopped); !errors.Is(err, row.want) {
				t.Fatalf("Stop = %v, want the nak's failure, %v: its flush confirms nothing written on the connection its message came on before that connection ended", err, row.want)
			}
		})
	}
}
