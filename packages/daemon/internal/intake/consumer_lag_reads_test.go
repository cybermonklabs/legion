package intake

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const unrelatedLagSubject = "notifications.unrelated.intake.lag"

func TestTheLagReadsNoMessageOfTheStream(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	clock := clocktest.New(time.Now())
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	consumers := openLagConsumers(t, js, migratedPool(t), spec)
	dispatch := dispatchConsumerName(spec.Project)
	const own, others = "notifications.dispatch.issue.CAPTURE-3.issue.updated", "private.OTHER.notifications.dispatch.issue.OTHER.OTHER-1.issue.updated"
	if filters := consumerInfo(t, stream, dispatch).Config.FilterSubjects; !filtersTake(filters, own) || filtersTake(filters, others) {
		t.Fatalf("control: the Dispatch consumer filters %q must take %s and ignore %s", filters, own, others)
	}
	reads := watchMessageReads(t, js.Conn())

	publish(t, js, others, []byte(`{}`))
	stored := storedMessage(t, stream, publish(t, js, own, capturedIssueUpdatedEnvelope(t)).Sequence)
	if sent := reads.taken(t); len(sent) != 1 || sent[0].Seq != stored.Sequence {
		t.Fatalf("control: the watch saw the message reads %+v, want the test's own of sequence %d", sent, stored.Sequence)
	}
	awaitWaiting(t, stream, dispatch, 1)
	lags := consumers.Lag(ctx)
	if names := lagNames(lags); !slices.Equal(names, []string{dispatch, wakeConsumerName(spec.Project), keptConsumerName(spec.Project)}) {
		t.Fatalf("Lag names %q, want the Dispatch, listener wake and stored notice consumers", names)
	}
	wantOldestUnknown(t, lagNamed(t, lags, dispatch), 1, "with a message no consumer delivered, behind another project's private one")
	if sent := reads.taken(t); len(sent) != 0 {
		t.Errorf("the lag with a message no consumer delivered sent the message reads %+v, want none", sent)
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
	if sent := reads.taken(t); len(sent) != 0 {
		t.Errorf("the lag with the one waiting message in its handler sent the message reads %+v, want none", sent)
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
