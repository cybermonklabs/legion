package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type sweepClock struct {
	clock.Clock
	ahead atomic.Int64
}

func newSweepClock() *sweepClock { return &sweepClock{Clock: clock.Real()} }

func (c *sweepClock) Now() time.Time { return c.Clock.Now().Add(time.Duration(c.ahead.Load())) }

func (c *sweepClock) step() { c.ahead.Add(int64(time.Second)) }

var failsCapture3 = handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
	if issue, ok := fact.(DispatchIssue); ok && issue.Key == "CAPTURE-3" {
		return Result{}, errAlwaysFails
	}
	_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ('applied')`)
	return Result{}, err
})

func waitOpenFailures(t *testing.T, pool *pgxpool.Pool, consumer string, seqs ...uint64) {
	t.Helper()
	testwait.Eventually(t, "an open failure of each failing message", func() bool {
		for _, seq := range seqs {
			if f, ok := intakeRecordOf(t, pool, consumer, seq); !ok || f.GivenUp() {
				return false
			}
		}
		return true
	})
}

func waitAckFloor(t *testing.T, stream jetstream.Stream, consumer string, seq uint64) {
	t.Helper()
	testwait.Eventually(t, "the ack floor at the failing messages", func() bool {
		item, err := stream.Consumer(context.Background(), consumer)
		return err == nil && item.CachedInfo().AckFloor.Stream >= seq
	})
}

func TestASweepGivesUpAFailingMessageItsConsumerWasMadeAgainPast(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		deliverNew bool
	}{
		{name: "made again at the next message", deliverNew: true},
		{name: "made again by OpenConsumers at a later stored position"},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
			recordCaptureIssue(t, pool, "CAPTURE-3")
=======
			seedGiveUpIssue(t, pool)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
			createWrites(t, pool)
			js, stream := testJetStream(t)
			clock := newSweepClock()
			spec := consumerSpec(&lockedBuffer{})
			spec.Clock = clock
			feed := capturedFeed(t)
			spec.ReadDispatchEvent = feed.read
			consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
			if err != nil {
				t.Fatalf("OpenConsumers: %v", err)
			}
			stop := runConsumers(t, consumers, failsCapture3)
			captured := capturedIssueUpdatedEnvelope(t)
			left := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", feed.renumbered(t, captured, 4401))
			touched := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", feed.renumbered(t, captured, 4402))
			applied := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
			dispatch := dispatchConsumerName(spec.Project)
			waitOpenFailures(t, pool, dispatch, left.Sequence, touched.Sequence)
			testwait.Eventually(t, "the fact behind the failing messages applied", func() bool { return writeCount(t, pool) == 1 })
			stop()

			filters := consumerInfo(t, stream, dispatch).Config.FilterSubjects
			if err := stream.DeleteConsumer(context.Background(), dispatch); err != nil {
				t.Fatalf("delete the Dispatch durable: %v", err)
			}
			if row.deliverNew {
				if _, err := stream.CreateConsumer(context.Background(), jetstream.ConsumerConfig{Durable: dispatch, FilterSubjects: filters,
					AckPolicy: jetstream.AckExplicitPolicy, AckWait: spec.AckWait, DeliverPolicy: jetstream.DeliverNewPolicy}); err != nil {
					t.Fatalf("make the Dispatch durable again at the next message: %v", err)
				}
			} else if consumers, err = OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec); err != nil {
				t.Fatalf("OpenConsumers at the stored position: %v", err)
			}
			waitAckFloor(t, stream, dispatch, applied.Sequence-1)

			sweep := consumers.failureSweep()
			clock.step()
			sweep.pass(context.Background())
			for _, seq := range []uint64{left.Sequence, touched.Sequence} {
				if f, _ := intakeRecordOf(t, pool, dispatch, seq); f.GivenUp() {
					t.Fatalf("the record of message %d = %+v after the first pass that found it below the floor, want it open", seq, f)
				}
			}
			clock.step()
			touch, _ := intakeRecordOf(t, pool, dispatch, touched.Sequence)
			if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
				_, err := record.NewStore().NoteRedelivery(context.Background(), tx, touch.IntakeMessage, touch.Deliveries+1, clock.Now())
				return err
			}); err != nil {
				t.Fatalf("note a delivery of message %d: %v", touched.Sequence, err)
			}
			clock.step()
			sweep.pass(context.Background())
			given, _ := intakeRecordOf(t, pool, dispatch, left.Sequence)
			if given.GiveUpReason != record.GiveUpConsumerMovedPast || given.LastError != record.ConsumerMovedPastError {
				t.Fatalf("the record of message %d = %+v after the second pass, want it given up because its consumer moved past it", left.Sequence, given)
			}
			if f, _ := intakeRecordOf(t, pool, dispatch, touched.Sequence); f.GivenUp() {
				t.Fatalf("the record of message %d = %+v, want it open: a delivery wrote it after the first pass", touched.Sequence, f)
			}

			again, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
			if err != nil {
				t.Fatalf("OpenConsumers: %v", err)
			}
			again.sweepEvery = 100 * time.Millisecond
			defer runConsumers(t, again, failsCapture3)()
			if f := waitGivenUp(t, pool, dispatch, touched.Sequence); f.GiveUpReason != record.GiveUpConsumerMovedPast {
				t.Fatalf("the record of message %d = %+v, want it given up by Run's sweep because its consumer moved past it", touched.Sequence, f)
			}
		})
	}
}

//nolint:paralleltest // it stops the consumers between the first failure and the 500 ms nak delay, so its one delivery holds only inside a margin the load of tests beside it can eat.
func TestASweepGivesUpAFailingMessageTheStreamDeleted(t *testing.T) {
	pool := migratedPool(t)
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	recordCaptureIssue(t, pool, "CAPTURE-3")
=======
	seedGiveUpIssue(t, pool)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, MaxAge: 3 * time.Second})
	spec := consumerSpec(&lockedBuffer{})
	spec.NakDelay, spec.NakDelayCap = 500*time.Millisecond, 500*time.Millisecond
	alwaysFails := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails })
	stop := startConsume(t, js, spec, pool, alwaysFails)
	sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	dispatch := dispatchConsumerName(spec.Project)
	waitOpenFailures(t, pool, dispatch, sent.Sequence)
	stop()

	testwait.Eventually(t, "the stream's deletion of the message", func() bool {
		_, err := stream.GetMsg(context.Background(), sent.Sequence)
		return errors.Is(err, jetstream.ErrMsgNotFound)
	})
	waitAckFloor(t, stream, dispatch, sent.Sequence)
	consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	consumers.sweepEvery = 100 * time.Millisecond
	defer runConsumers(t, consumers, alwaysFails)()
	if given := waitGivenUp(t, pool, dispatch, sent.Sequence); given.GiveUpReason != record.GiveUpConsumerMovedPast || given.Deliveries != 1 {
		t.Fatalf("the record = %+v, want it given up at its one delivery because its consumer moved past it", given)
	}
}

func TestTheSweepGivesUpAFailingMessageOfEachFixedDurable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	recordCaptureIssue(t, pool, "CAPTURE-3")
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
=======
	seedGiveUpIssue(t, pool)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, _ := freshJetStream(t)
	spec := freshSpec(t, &lockedBuffer{}, js)
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	alwaysFails := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails })
	stop := startConsume(t, js, spec, pool, alwaysFails)
	notice := expiredKeptNotice()
	ready := envelopeJSON(t, "listener-ready-sweep", "envoy", fmt.Sprintf(`{"kind":%q,"session":"session-sweep","at":%d}`, ListenerWakeAgent, time.Now().UnixMilli()))
	failing := map[string]uint64{
		dispatchConsumerName(spec.Project): publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t)).Sequence,
		wakeConsumerName(spec.Project):     publish(t, js, legionWakeSubject, ready).Sequence,
		keptConsumerName(spec.Project):     publishKeptNotice(t, js, keptNoticeOn(t, notice, spec.Project), notice.id, []byte(notice.body)).Sequence,
	}
	for name, seq := range failing {
		waitOpenFailures(t, pool, name, seq)
	}
	stop()
	for name, seq := range failing {
		config := consumerInfo(t, stream, name).Config
		if err := stream.DeleteConsumer(ctx, name); err != nil {
			t.Fatalf("delete %s: %v", name, err)
		}
		config.DeliverPolicy = jetstream.DeliverNewPolicy
		if _, err := stream.CreateConsumer(ctx, config); err != nil {
			t.Fatalf("make %s again at the next message: %v", name, err)
		}
		waitAckFloor(t, stream, name, seq)
	}
	consumers := openIntake(t, js, pool, spec)
	consumers.sweepEvery = 100 * time.Millisecond
	defer runConsumers(t, consumers, alwaysFails)()
	for name, seq := range failing {
		t.Run(name, func(t *testing.T) {
			if given := waitGivenUp(t, pool, name, seq); given.GiveUpReason != record.GiveUpConsumerMovedPast {
				t.Fatalf("the record of %s's message %d = %+v, want it given up because its consumer moved past it", name, seq, given)
			}
		})
	}
}

func TestTheSweepGivesUpWithinFiveMinutesOfTheConsumerMovingPast(t *testing.T) {
	t.Parallel()
	if within := 2*failureSweepEvery + consumerLagBound; within >= 5*time.Minute {
		t.Fatalf("the sweep gives up a message the consumer moved past within %s, want under 5m", within)
	}
}

func TestAFilterChangeDeliversAPendingMessageAgainAndLeavesNoOpenFailure(t *testing.T) {
	t.Parallel()
	for _, scoped := range []bool{false, true} {
		t.Run(fmt.Sprintf("scoped_nats_intake=%t", scoped), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			js := testnats.JetStream(t)
			stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>", "private.*.notifications.>"}})
			spec := consumerSpec(&lockedBuffer{})
			spec.NakDelay = time.Second
			spec.Scoped = scoped
			subject, envelope := capturedProjectEnvelope(t)
			var event envoyEnvelope
			if err := json.Unmarshal(envelope, &event); err != nil {
				t.Fatal(err)
			}
			spec.ReadDispatchProjectEvent = func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
				return json.RawMessage(event.Payload), project == "ACME" && id == 5, nil
			}
			consumers := openIntake(t, js, pool, spec)
			if err := consumers.SetRankProjects(t.Context(), []string{"ACME"}); err != nil {
				t.Fatal(err)
			}
			defer runConsumers(t, consumers, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails }))()
			sent := publish(t, js, subject, envelope)
			lane := dispatchConsumerName(spec.Project)
			if scoped {
				lane = "legion-go-CAPTURE-project"
			}
			waitOpenFailures(t, pool, lane, sent.Sequence)
			if err := consumers.SetRankProjects(t.Context(), nil); err != nil {
				t.Fatalf("SetRankProjects: %v", err)
			}
			assertAcknowledgedThrough(t, stream, lane, sent)
			testwait.Eventually(t, "the open failure deleted", func() bool {
				_, found := intakeRecordOf(t, pool, lane, sent.Sequence)
				return !found
			})
		})
	}
}
