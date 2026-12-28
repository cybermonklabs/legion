package bus

import (
	"context"
	"errors"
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
// "Not found" alone says that the delete was carried out and ends the call; a consumer that is still
// there, or a read that no server answers, leaves the call waiting for the delete's own answer to
// the end of its budget, since the delete can still arrive. Nothing is deleted twice, and the read
// takes one of the two places of the listener's repeated reads or is not sent.
//
//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestAConsumerDeleteNoServerAnswersIsFollowedByOneRead(t *testing.T) {
	const unheard = "test.consumer.delete.unheard"
	for _, row := range []struct {
		name           string
		carriedOut     bool
		readUnanswered bool
		placesTaken    bool
		reads          int
		deletedAt      time.Duration
		stillHeld      bool
	}{
		{name: "carried out, its answer lost", carriedOut: true, reads: 1, deletedAt: 2 * time.Second},
		{name: "never carried out", reads: 1, stillHeld: true},
		{name: "carried out, and the read unanswered too", carriedOut: true, readUnanswered: true, reads: 1},
		{name: "carried out, with two repeats open", carriedOut: true, placesTaken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			owner, _ := sessionConsumersOnStream(t)
			name := fixedName(t, "ses_delete_unanswered")
			config := jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy, FilterSubject: "notifications.agent." + name}
			if _, err := owner.upsertConsumer(testwait.Context(t), name, config, "create"); err != nil {
				t.Fatalf("create the consumer the delete is of: %v", err)
			}
			if _, err := owner.Connection().Subscribe(unheard, func(*natsgo.Msg) {
				if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
					t.Errorf("carry the delete out: %v", err)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := owner.Connection().Flush(); err != nil {
				t.Fatal(err)
			}
			readRelay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("INFO", name))
			if row.readUnanswered {
				readRelay.Arm(16)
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
			call := runCall(func() (bool, error) { return consumers.delete(ctx, name) })
			awaitSent(t, deleteRelay, 1, "the delete, which no server answers")
			if row.carriedOut {
				testwait.Until(t, "the delete to be carried out", func() (error, bool) {
					_, err := owner.JS().ConsumerInfo(Stream, name)
					return err, errors.Is(err, natsgo.ErrConsumerNotFound)
				})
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
				if row.stillHeld {
					testwait.Until(t, "the line of the read that found the consumer", func() (string, bool) {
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
			if want := row.reads; !row.readUnanswered && lines != want {
				t.Errorf("%d lines of the read, want %d", lines, want)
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
	call := runCall(func() (bool, error) { return consumers.delete(ctx, name) })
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
