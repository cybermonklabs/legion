package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const unrelatedLagSubject = "notifications.unrelated.intake.lag"

func TestTheLagAsksByItsConsumersFiltersOnlyForWhatItDoesNotHold(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	clock := clocktest.New(time.Now())
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	dispatch := dispatchConsumerName(spec.Project)
	const subject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	filters := consumerInfo(t, stream, dispatch).Config.FilterSubjects
	if len(filters) < 2 || !filtersTake(filters, subject) || filtersTake(filters, unrelatedLagSubject) {
		t.Fatalf("control: the Dispatch consumer filters %q must take %s, ignore %s, and include several filters", filters, subject, unrelatedLagSubject)
	}
	reads := watchMessageReads(t, js.Conn())

	stored := storedMessage(t, stream, publish(t, js, subject, capturedIssueUpdatedEnvelope(t)).Sequence)
	for range 20 {
		publish(t, js, unrelatedLagSubject, []byte(`{}`))
	}
	awaitWaiting(t, stream, dispatch, 1)
	reads.taken(t)
	if names := lagNames(consumers.Lag(ctx)); !slices.Equal(names, []string{dispatch, wakeConsumerName(spec.Project), keptConsumerName(spec.Project)}) {
		t.Fatalf("Lag names %q, want the Dispatch, listener wake and stored notice consumers", names)
	}
	undelivered := reads.taken(t)
	if want := (messageRead{Seq: stored.Sequence, NextFor: filters[0]}); len(undelivered) != 1 || undelivered[0] != want {
		t.Errorf("the lag with a message no consumer delivered sent the message reads %+v, want only %+v, whose answer is the message right after the ack floor", undelivered, want)
	}

	entered := make(chan struct{}, 1)
	stop := runConsumers(t, consumers, handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		entered <- struct{}{}
		<-ctx.Done()
		return Result{}, ctx.Err()
	}))
	defer stop()
	waitEntered(t, entered, "the Dispatch issue event")
	const waited = 3 * time.Hour
	clock.Advance(waited)
	reads.taken(t)
	got := lagNamed(t, consumers.Lag(ctx), dispatch)
	if got.Waiting != 1 || !got.OldestAt.Equal(stored.Time) || got.OldestAge != clock.Now().Sub(stored.Time) || got.Unavailable != "" {
		t.Errorf("Dispatch consumer with one message in its handler for %s = %+v, want it waiting since %s, %s", waited, got, stored.Time, clock.Now().Sub(stored.Time))
	}
	if held := reads.taken(t); len(held) != 0 {
		t.Errorf("the lag with the one waiting message in its handler sent the message reads %+v, want none", held)
	}
}

func TestTheLagNeverAsksForAnotherProjectsPrivateMessage(t *testing.T) {
	t.Parallel()
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	consumers := openLagConsumers(t, js, migratedPool(t), consumerSpec(&lockedBuffer{}))
	dispatch := dispatchConsumerName(consumers.spec.Project)
	filters := consumerInfo(t, stream, dispatch).Config.FilterSubjects
	const others = "private.OTHER.notifications.dispatch.issue.OTHER.OTHER-1.issue.updated"
	if filtersTake(filters, others) {
		t.Fatalf("control: the Dispatch consumer filters %q take %s", filters, others)
	}
	publish(t, js, others, []byte(`{}`))
	oldest := storedMessage(t, stream, publish(t, js, "private.CAPTURE.notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t)).Sequence)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	awaitWaiting(t, stream, dispatch, 2)
	reads := watchMessageReads(t, js.Conn())

	wantOldest(t, lagNamed(t, consumers.Lag(testwait.Context(t)), dispatch), 2, oldest, "with another project's private message right after its ack floor")
	var asked []string
	for _, read := range reads.taken(t) {
		asked = append(asked, read.NextFor)
	}
	if !slices.Equal(asked, filters) {
		t.Errorf("the lag asked for messages by %q, want one read for each filter of the consumer, %q", asked, filters)
	}

	at, err := consumers.oldestWaiting(testwait.Context(t), newConsumerProgress(dispatch), &jetstream.ConsumerInfo{Config: jetstream.ConsumerConfig{
		FilterSubjects: []string{unrelatedLagSubject, legionWakeSubject}}})
	if !errors.Is(err, errOldestNotHeld) || !at.IsZero() {
		t.Errorf("the oldest message of filters that take none = %s, %v; want no time and %q", at, err, OldestNotHeld)
	}
}

type messageRead struct {
	Seq     uint64 `json:"seq"`
	NextFor string `json:"next_by_subj"`
}

type messageReads struct {
	conn     *nats.Conn
	received chan *nats.Msg
}

func watchMessageReads(t *testing.T, conn *nats.Conn) *messageReads {
	t.Helper()
	reads := &messageReads{conn: conn, received: make(chan *nats.Msg, 1<<10)}
	sub, err := conn.ChanSubscribe("$JS.API.STREAM.MSG.GET.>", reads.received)
	if err != nil {
		t.Fatalf("watch the message reads: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the message reads: %v", err)
	}
	return reads
}

func (r *messageReads) taken(t *testing.T) []messageRead {
	t.Helper()
	if err := r.conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the message reads: %v", err)
	}
	var taken []messageRead
	for {
		select {
		case request := <-r.received:
			var read messageRead
			if err := json.Unmarshal(request.Data, &read); err != nil {
				t.Fatalf("decode the message read %s: %v", request.Data, err)
			}
			taken = append(taken, read)
		default:
			return taken
		}
	}
}
