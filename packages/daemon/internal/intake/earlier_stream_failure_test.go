package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The stream was made again, so its first message has the sequence of a message that failed in the
// earlier one. The failure moves to the rank consumer, which then delivers the current message.
func TestAnEarlierStreamsFailureOutlivesTheCurrentMessageAtItsSequence(t *testing.T) {
	t.Parallel()
	const earlierEvent, currentEvent = 1, 2
	const rank = "legion-go-CAPTURE-project"
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	clock := newSweepClock()
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped, spec.Clock = true, clock
	spec.ReadDispatchProjectEvent = func(_ context.Context, _ string, id int64) (json.RawMessage, bool, error) {
		return rankEvent(id), true, nil
	}
	subject := projectEventSubject(captureProject, "project.updated")
	envelope := func(event int64) []byte {
		return envelopeJSON(t, DispatchEventID(event), "dispatch", string(rankEvent(event)))
	}

	const seq = 1
	payload := envelope(earlierEvent)
	storedAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	streamCreated := stream.CachedInfo().Created.Add(-100 * time.Hour).UTC().Truncate(time.Microsecond)
	var id int64
	if err := pool.QueryRow(ctx, `insert into intake_failures
		(project, consumer, subject, stream_seq, stored_at, payload, first_failed_at, updated_at, deliveries, ended_delivery, last_error, stream_created)
		values ($1, $2, $3, $4, $5, $6, $5, $5, 1, 1, 'the read failed', $7) returning id`,
		spec.Project, dispatchConsumerName(spec.Project), []byte(subject), int64(seq), storedAt, payload, streamCreated).Scan(&id); err != nil {
		t.Fatal(err)
	}
	earlier := func(when string) record.IntakeFailure {
		t.Helper()
		for _, failure := range intakeRecords(t, pool) {
			if failure.ID != id {
				continue
			}
			var created time.Time
			if err := pool.QueryRow(ctx, `select stream_created from intake_failures where id = $1`, id).Scan(&created); err != nil {
				t.Fatal(err)
			}
			if failure.Consumer != rank || failure.StreamSeq != seq || !failure.StoredAt.Equal(storedAt) || !created.Equal(streamCreated) || !bytes.Equal(failure.Payload, payload) {
				t.Fatalf("%s, the earlier stream's failure = %+v of the stream made at %s, want its own message under %s", when, failure, created, rank)
			}
			return failure
		}
		t.Fatalf("%s, the earlier stream's failure is gone", when)
		return record.IntakeFailure{}
	}

	applied := make(chan int64, 4)
	var failing atomic.Bool
	failing.Store(true)
	handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		if failing.Load() {
			return Result{}, errors.New("the event cannot be applied yet")
		}
		applied <- fact.(ProjectUpdated).Seq
		return Result{}, nil
	})
	consumers := openIntake(t, js, pool, spec)
	defer consumers.Close()
	earlier("after the move")
	stop := runConsumers(t, consumers, handler)
	defer stop()

	current := publish(t, js, subject, envelope(currentEvent))
	if current.Sequence != seq {
		t.Fatalf("control: the current message has the sequence %d, want the failure's, %d", current.Sequence, seq)
	}
	testwait.Eventually(t, "a failure record of the current message beside the earlier one", func() bool { return len(intakeRecords(t, pool)) == 2 })
	if failure := earlier("after the current message failed"); failure.GivenUp() || failure.Deliveries != 1 {
		t.Fatalf("the current message's failure wrote the earlier stream's record: %+v", failure)
	}
	failing.Store(false)
	if got := testwait.Receive(t, "the current message", applied); got != currentEvent {
		t.Fatalf("the delivery applied event %d, want the current message's, %d", got, currentEvent)
	}
	assertAcknowledgedThrough(t, stream, rank, current)
	testwait.Eventually(t, "the current message's own record to go", func() bool { return len(intakeRecords(t, pool)) == 1 })
	if failure := earlier("after the current message was applied"); failure.GivenUp() {
		t.Fatalf("the current message's delivery closed the earlier stream's record: %+v", failure)
	}

	sweep := consumers.failureSweep()
	for range 2 {
		clock.step()
		sweep.pass(ctx)
	}
	if failure := earlier("after the sweep"); failure.GiveUpReason != record.GiveUpConsumerMovedPast || !failure.ClosedAt.IsZero() {
		t.Fatalf("the sweep left the earlier stream's record %+v, want it given up and open to a replay", failure)
	}

	position := func() (seq int64, at time.Time) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select stream_seq, stream_time from consumer_positions where consumer = $1`, rank).Scan(&seq, &at); err != nil {
			t.Fatal(err)
		}
		return seq, at
	}
	// A replay that carried a position would move this one, which is behind both messages.
	if _, err := pool.Exec(ctx, `update consumer_positions set stream_seq = 0, stream_time = $2 where consumer = $1`, rank, storedAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	seqBefore, timeBefore := position()
	answer, err := giveUpsOf(t, pool, spec, handler).Replay(ctx, record.IntakeSelector{ID: id}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied {
		t.Fatalf("the replay answered %+v, %v; want the event applied", answer, err)
	}
	if got := testwait.Receive(t, "the replayed event", applied); got != earlierEvent {
		t.Fatalf("the replay applied event %d, want the earlier stream's, %d", got, earlierEvent)
	}
	if seqAfter, timeAfter := position(); seqAfter != seqBefore || !timeAfter.Equal(timeBefore) {
		t.Errorf("the replay moved %s's place from %d at %s to %d at %s, want it left", rank, seqBefore, timeBefore, seqAfter, timeAfter)
	}
	if failure := earlier("after the replay"); failure.ClosedHow != record.IntakeApplied {
		t.Errorf("the replayed record = %+v, want it closed as applied", failure)
	}
}
