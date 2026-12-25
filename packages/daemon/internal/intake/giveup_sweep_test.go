package intake

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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

func TestTheFailureSweepClosesRetiredCheckStatesWithoutGivingThemUp(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := migratedPool(t)
	registerCaptureController(t, pool)
	js, stream := testJetStream(t)
	clock := newSweepClock()
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	var wakes []string
	spec.DispatchGivenUp = func(issue string) { wakes = append(wakes, issue) }
	consumers, err := OpenConsumers(ctx, js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatal(err)
	}
	name := dispatchConsumerName(spec.Project)
	durable, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	fixture := readCheckStateChangedFixture(t)
	var check map[string]any
	if err := json.Unmarshal(fixture.CheckForm, &check); err != nil {
		t.Fatal(err)
	}
	check["issue"] = "CAPTURE-3"
	feed := newDispatchFeed()
	first := dispatchEventEnvelope(t, feed, 1, fixture.Type, check)
	second := dispatchEventEnvelope(t, feed, 2, fixture.Type, check)
	fourth := dispatchEventEnvelope(t, feed, 4, fixture.Type, check)
	rows := []struct {
		subject  string
		envelope []byte
	}{
		{"notifications.dispatch.issue.CAPTURE-3.check.state_changed", first},
		{"notifications.dispatch.issue.CAPTURE.CAPTURE-3.check.state_changed", second},
		{"notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t)},
		{"notifications.dispatch.issue.CAPTURE.CAPTURE-3.check.state_changed", fourth},
	}
	var seqs []uint64
	for i, row := range rows {
		sent := publish(t, js, row.subject, row.envelope)
		batch, err := durable.Fetch(1, jetstream.FetchMaxWait(testwait.Remaining(t)))
		if err != nil {
			t.Fatal(err)
		}
		message := testwait.Receive(t, "the message whose old failure the sweep will read", batch.Messages())
		if message == nil {
			t.Fatalf("fetch the message at %d: %v", sent.Sequence, batch.Error())
		}
		meta, err := message.Metadata()
		if err != nil || meta.Sequence.Stream != sent.Sequence || message.Subject() != row.subject {
			t.Fatalf("the fetched message was %s at %v (%v), want %s at %d", message.Subject(), meta, err, row.subject, sent.Sequence)
		}
		seedFailure(t, pool, record.IntakeMessage{Project: spec.Project, Consumer: name, Subject: row.subject,
			StreamSeq: sent.Sequence, StoredAt: meta.Timestamp, Payload: row.envelope, EventSource: "dispatch"}, 1, 1, clock.Now())
		seqs = append(seqs, sent.Sequence)
		if i < 3 {
			if err := message.DoubleAck(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	waitOpenFailures(t, pool, name, seqs...)
	info, err := durable.Info(ctx)
	if err != nil || info.AckFloor.Stream != seqs[2] {
		t.Fatalf("the broker's ack floor = %+v (%v), want stream sequence %d", info, err, seqs[2])
	}

	sweep := consumers.failureSweep()
	clock.step()
	sweep.pass(ctx)
	for _, seq := range seqs[:2] {
		if _, found := intakeRecordOf(t, pool, name, seq); found {
			t.Errorf("the first sweep left an old failure on retired check-state message %d below the ack floor", seq)
		}
	}
	for _, seq := range seqs[2:] {
		if failure, found := intakeRecordOf(t, pool, name, seq); !found || failure.GivenUp() {
			t.Fatalf("the first sweep left %+v (found: %t) for message %d, want an open failure", failure, found, seq)
		}
	}
	clock.step()
	sweep.pass(ctx)
	clock.step()
	sweep.pass(ctx)
	if notice, count := giveUpNotices(t, pool); notice != 1 || count != 1 {
		t.Errorf("the sweep made %d controller notices counting %d give-ups, want one notice for the ordinary message only", notice, count)
	}
	if got := wakes; !slices.Equal(got, []string{"CAPTURE-4"}) {
		t.Errorf("the sweep woke reconciliation for %v, want only CAPTURE-4 once", got)
	}
	if failure, found := intakeRecordOf(t, pool, name, seqs[2]); !found || failure.GiveUpReason != record.GiveUpConsumerMovedPast {
		t.Errorf("the ordinary message's failure = %+v (found: %t), want the consumer-moved-past give-up", failure, found)
	}
	if failure, found := intakeRecordOf(t, pool, name, seqs[3]); !found || failure.GivenUp() {
		t.Errorf("the unacknowledged check-state failure = %+v (found: %t), want an open failure", failure, found)
	}
}

//nolint:paralleltest // it stops the consumers between the first failure and the 500 ms nak delay, so its one delivery holds only inside a margin the load of tests beside it can eat.
func TestASweepGivesUpAFailingMessageTheStreamDeleted(t *testing.T) {
	pool := migratedPool(t)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}, MaxAge: 3 * time.Second})
	spec := consumerSpec(&lockedBuffer{})
	spec.NakDelay, spec.NakDelayCap, spec.RetentionMargin = 500*time.Millisecond, 500*time.Millisecond, time.Nanosecond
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

func TestTheSweepGivesUpWithinFiveMinutesOfTheConsumerMovingPast(t *testing.T) {
	t.Parallel()
	if within := 2*failureSweepEvery + consumerLagBound; within >= 5*time.Minute {
		t.Fatalf("the sweep gives up a message the consumer moved past within %s, want under 5m", within)
	}
}

func TestAFilterChangeDeliversAPendingMessageAgainAndLeavesNoOpenFailure(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.NakDelay = time.Second
	consumers, err := OpenConsumers(context.Background(), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	defer runConsumers(t, consumers, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails }))()
	sent := publish(t, js, "notifications.github.sjawhar.legion.pr.42", capturedGitHubEnvelope(t, "pr-opened.json"))
	github := githubConsumerName(spec.Project)
	waitOpenFailures(t, pool, github, sent.Sequence)
	if err := consumers.SetRepositories(context.Background(), []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}); err != nil {
		t.Fatalf("SetRepositories: %v", err)
	}
	assertAcknowledgedThrough(t, stream, github, sent)
	testwait.Eventually(t, "the open failure deleted", func() bool {
		_, found := intakeRecordOf(t, pool, github, sent.Sequence)
		return !found
	})
}
