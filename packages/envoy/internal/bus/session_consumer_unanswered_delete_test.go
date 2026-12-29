package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A delete that no server has answered after 2 seconds is followed by one read of the consumer.
// "Not found" alone ends the call; a consumer that is still there, a read that no server answers and
// one that ends with any other error leave the call waiting for the delete's own answer to the end of
// its budget, since the delete can still arrive. Nothing is deleted twice, and the read
// takes one of the two places of the listener's repeated reads or is not sent.
//
//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestAConsumerDeleteNoServerAnswersIsFollowedByOneRead(t *testing.T) {
	const unheard, refused = "test.consumer.delete.unheard", "test.consumer.read.refused"
	for _, row := range []struct {
		name           string
		carriedOut     bool
		readUnanswered bool
		readGoesTo     string
		placesTaken    bool
		reads          int
		lines          int
		deletedAt      time.Duration
		stillHeld      bool
	}{
		{name: "carried out, its answer lost", carriedOut: true, reads: 1, lines: 1, deletedAt: 2 * time.Second},
		{name: "never carried out", reads: 1, lines: 1, stillHeld: true},
		{name: "carried out, and the read unanswered too", carriedOut: true, readUnanswered: true, reads: 1},
		{name: "carried out, and the read answered with another error", carriedOut: true, readGoesTo: refused, reads: 1, lines: 1},
		{name: "carried out, and the read failed at once", carriedOut: true, readGoesTo: "test.consumer.read.nobody", reads: 1},
		{name: "carried out, with two repeats open", carriedOut: true, placesTaken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			owner, _ := sessionConsumersOnStream(t)
			name := fixedName(t, "ses_delete_unanswered")
			config := jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "notifications.agent." + name}
			if _, err := owner.upsertConsumer(testwait.Context(t), name, config, "create"); err != nil {
				t.Fatalf("create the consumer the delete is of: %v", err)
			}
			carriedOut := make(chan error, 1)
			if _, err := owner.Connection().Subscribe(unheard, func(*natsgo.Msg) {
				carriedOut <- owner.JS().DeleteConsumer(Stream, name)
			}); err != nil {
				t.Fatal(err)
			}
			answer := fmt.Appendf(nil, `{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":%d,"description":"JetStream system temporarily unavailable"}}`, clusterNotAvailable)
			if _, err := owner.Connection().Subscribe(refused, func(m *natsgo.Msg) { _ = m.Respond(answer) }); err != nil {
				t.Fatal(err)
			}
			if err := owner.Connection().Flush(); err != nil {
				t.Fatal(err)
			}
			readRelay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("INFO", name))
			if row.readUnanswered {
				readRelay.Arm(16)
			}
			if row.readGoesTo != "" {
				readRelay.Misdirect(0, 16, row.readGoesTo)
			}
			deleteRelay := testnats.StartUnansweredRelayOn(t, readRelay.URL(), consumerAPI("DELETE", name))
			if row.carriedOut {
				deleteRelay.Misdirect(0, 16, unheard)
			} else {
				deleteRelay.Arm(16)
			}
			fake, logs := clocktest.New(time.Now()), &logtest.Buffer{}
			client := relayedClient(t, deleteRelay, WithClock(fake), withLossAtOnce(), WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
			consumers := &SessionConsumers{client: client}
			if row.placesTaken {
				for range cap(openConsumerReadRepeats) {
					openConsumerReadRepeats <- struct{}{}
				}
				t.Cleanup(func() {
					for range cap(openConsumerReadRepeats) {
						<-openConsumerReadRepeats
					}
				})
			}

			start := fake.Now()
			ctx, cancel := clock.WithShownTimeout(fake, testwait.Context(t), 5*time.Second)
			defer cancel()
			call := runCall(func() (bool, error) {
				deleted, _, err := consumers.deleteOrGone(ctx, name)
				return deleted, err
			})
			awaitSent(t, deleteRelay, 1, "the delete, which no server answers")
			if row.carriedOut {
				if err := testwait.Receive(t, "the delete to be carried out", carriedOut); err != nil {
					t.Fatalf("carry the delete out: %v", err)
				}
			}
			standJustBefore(t, fake, start.Add(2*time.Second), "the read")
			if n := readRelay.Sent(); n != 0 {
				t.Fatalf("%d reads before 2 s, want none", n)
			}
			fake.Set(start.Add(2 * time.Second))
			if row.deletedAt == 0 {
				if row.placesTaken {
					moveTo(t, fake, start.Add(2250*time.Millisecond), "the end of the read's wait for a place")
				} else {
					awaitSent(t, readRelay, 1, "the read")
				}
				if row.lines > 0 {
					testwait.Until(t, "the line of the answered read", func() (string, bool) {
						logged := logs.String()
						return logged, strings.Contains(logged, "consumer delete not answered, so the consumer was read")
					})
				}
				standJustBefore(t, fake, start.Add(5*time.Second), "the delete's budget")
				if call.ended() {
					t.Fatal("the delete ended before its budget, though nothing showed it carried out")
				}
				fake.Set(start.Add(5 * time.Second))
				if deleted, err := call.await(t, "the delete to end with its budget"); deleted || !errors.Is(err, errDeleteUnanswered) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("the delete = %t, %v; want it unanswered at its budget's end", deleted, err)
				}
			} else if deleted, err := call.await(t, "the read to show the consumer gone"); !deleted || err != nil {
				t.Fatalf("the delete = %t, %v; want it carried out", deleted, err)
			}
			if sent := readRelay.Sent(); sent != row.reads {
				t.Errorf("%d reads, want %d", sent, row.reads)
			}
			if sent := deleteRelay.Sent(); sent != 1 {
				t.Errorf("%d deletes sent, want the one that can still arrive", sent)
			}
			if _, err := owner.JS().ConsumerInfo(Stream, name); (err == nil) != row.stillHeld {
				t.Errorf("the consumer's info = %v, want it held %t", err, row.stillHeld)
			}
			lines := 0
			for _, line := range logtest.JSONLines(t, logs.String()) {
				if line["msg"] == "consumer delete not answered, so the consumer was read" {
					lines++
					if line["consumer"] != name || line["gone"] != (row.deletedAt != 0) {
						t.Errorf("the listener logged %v, want %s gone %t", line, name, row.deletedAt != 0)
					}
				}
			}
			if lines != row.lines {
				t.Errorf("%d lines of the read, want %d", lines, row.lines)
			}
		})
	}
}

//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestAConsumerDeleteEndsWithItsBudgetWhileItsReadIsStuckAtItsPublish(t *testing.T) {
	name := fixedName(t, "ses_delete_read_stuck")
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("DELETE", name))
	relay.Arm(16)
	fake := clocktest.New(time.Now())
	client := relayedClient(t, relay, WithClock(fake), withLossAtOnce())
	consumers := &SessionConsumers{client: client}
	start := fake.Now()
	ctx, cancel := clock.WithShownTimeout(fake, testwait.Context(t), 5*time.Second)
	defer cancel()
	call := runCall(func() (bool, error) {
		deleted, _, err := consumers.deleteOrGone(ctx, name)
		return deleted, err
	})
	awaitSent(t, relay, 1, "the delete, which no server answers")
	stuck, release := make(chan struct{}, 1), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	publish := func(context.Context) {
		stuck <- struct{}{}
		<-release
	}
	client.beforeConfirmedPublish.Store(&publish)
	moveTo(t, fake, start.Add(2*time.Second), "the read")
	testwait.Receive(t, "the read to be stuck at its publish", stuck)
	moveTo(t, fake, start.Add(5*time.Second), "the budget's end")
	if deleted, err := call.await(t, "the delete to end with its budget while its read is stuck"); deleted || !errors.Is(err, errDeleteUnanswered) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the delete = %t, %v; want it unanswered at its budget's end", deleted, err)
	}
	if open := len(openConsumerReadRepeats); open != 1 {
		t.Errorf("%d reads are counted open while one is stuck, want 1", open)
	}
	free()
	untilNoRepeatIsOpen(t)
}

// A consumer that is deleted to be made again under its name waits for the delete's own answer: where
// a read showed it gone, the delete could still arrive and take the new one.
//
//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestTheDeleteOfAConsumerThatIsMadeAgainWaitsForItsOwnAnswer(t *testing.T) {
	const unheard = "test.consumer.delete.made_again"
	owner, _ := sessionConsumersOnStream(t)
	name := fixedName(t, "ses_delete_made_again")
	if _, err := owner.Connection().Subscribe(unheard, func(*natsgo.Msg) {}); err != nil {
		t.Fatal(err)
	}
	if err := owner.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	readRelay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("INFO", name))
	deleteRelay := testnats.StartUnansweredRelayOn(t, readRelay.URL(), consumerAPI("DELETE", name))
	deleteRelay.Misdirect(0, 16, unheard)
	fake := clocktest.New(time.Now())
	consumers := &SessionConsumers{client: relayedClient(t, deleteRelay, WithClock(fake), withLossAtOnce())}
	ctx, cancel := clock.WithShownTimeout(fake, testwait.Context(t), 5*time.Second)
	defer cancel()
	call := runCall(func() (bool, error) { return consumers.delete(ctx, name) })
	awaitSent(t, deleteRelay, 1, "the delete, which no server answers")
	fake.Advance(5 * time.Second)
	if deleted, err := call.await(t, "the delete to end with its budget"); deleted || !errors.Is(err, errDeleteUnanswered) {
		t.Fatalf("the delete of a consumer that is gone answered %t (%v), want %v", deleted, err, errDeleteUnanswered)
	}
	if reads := readRelay.Sent(); reads != 0 {
		t.Errorf("the delete read the consumer %d times, want none", reads)
	}
}
