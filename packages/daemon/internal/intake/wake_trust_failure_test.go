package intake

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestPostRestoreWakeFailureCanBeReplayedInTheNewGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := boundSpec(logs, 2, time.Hour)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	for range 4 {
		publish(t, js, "notifications.rollback-fixture", []byte("{}"))
	}
	prior := wakeTestRecord(publish(t, js, "notifications.rollback-fixture", []byte("{}")).Sequence)
	writeWakeTrustRecord(t, spec.WakeTrustFile, prior)
	openIntake(t, js, pool, spec).Close()
	original := heldInfo(t, stream, wakeTestProject)
	if original == nil {
		t.Fatal("no generation-1 project durable")
	}
	if err := js.DeleteStream(ctx, notificationStream); err != nil {
		t.Fatal(err)
	}
	stream = testnats.CreateStream(t, js, wakeTestConfig())
	if _, err := stream.CreateConsumer(ctx, original.Config); err != nil {
		t.Fatal(err)
	}
	observed := publish(t, js, "notifications.rollback-fixture", []byte("{}")).Sequence
	if observed >= prior.Sequence {
		t.Fatalf("the restored tail %d is not below the old boundary %d", observed, prior.Sequence)
	}
	for seq := observed; seq < prior.Sequence; seq++ {
		publish(t, js, "notifications.rollback-fixture", []byte("{}"))
	}
	fail := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails })
	stopOld := runConsumers(t, openIntake(t, js, pool, spec), fail)
	wake := publishWakeTestFact(t, js, wakeTestPrivate, "wake-published-after-restore")
	var first record.IntakeFailure
	testwait.Eventually(t, "generation 1 records a failure of the post-restore wake", func() bool {
		var found bool
		first, found = intakeRecordOf(t, pool, wakeTestProject, wake.Sequence)
		return found && first.WakeRecordGeneration == 1 && !first.GivenUp() && first.EndedDelivery > 0
	})
	stopOld()

	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeRollbackRecord(prior, observed))
	spec.GiveUpAfter = time.Nanosecond
	newReader := openIntake(t, js, pool, spec)
	if newReader.projectWake.Load() != nil {
		t.Fatal("generation 2 opened the old durable before retirement")
	}
	if err := stream.DeleteConsumer(ctx, wakeTestProject); err != nil {
		t.Fatal(err)
	}
	runConsumers(t, newReader, fail)
	var second record.IntakeFailure
	if !testwait.Holds(projectWakeRetryInterval+spec.AckWait+5*time.Second, 100*time.Millisecond, func() bool {
		for _, row := range intakeRecords(t, pool) {
			if row.Consumer == wakeTestProject && row.StreamSeq == wake.Sequence && row.WakeRecordGeneration == 2 && row.GivenUp() {
				second = row
				return true
			}
		}
		return false
	}) {
		t.Fatal("the same post-restore wake did not reach a generation-2 give-up")
	}
	if second.ID == first.ID || !second.StoredAt.Equal(first.StoredAt) || second.GiveUpReason != record.GiveUpBound || second.Deliveries != 2 {
		t.Fatalf("the two generations did not record separate failures of the same broker message: first=%+v second=%+v", first, second)
	}
	assertAcknowledgedThrough(t, stream, wakeTestProject, wake)
	for _, row := range intakeRecords(t, pool) {
		if row.ID == first.ID && !row.GivenUp() {
			t.Fatal("the replacement's give-up left an open failure from the prior generation")
		}
	}
	publish(t, js, "notifications.rollback-fixture", []byte("{}"))
	if err := stream.DeleteMsg(ctx, wake.Sequence); err != nil {
		t.Fatal(err)
	}
	var applied string
	replay, err := NewGiveUps(newReader.Records(), handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		applied = fact.(ListenerWake).Report
		return Result{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := replay.Replay(ctx, record.IntakeSelector{ID: second.ID}, "operator")
	if err != nil || applied != "wake-published-after-restore" || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayApplied {
		t.Fatalf("the generation-2 give-up did not replay: %+v, %v; applied %q", answer, err, applied)
	}
}

func TestSuccessfulProjectWakeDeliveryClearsOpenFailuresFromBothGenerations(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	before := publish(t, js, "notifications.rollback-fixture", []byte("{}"))
	prior := wakeTestRecord(4)
	for seq := before.Sequence; seq < prior.Sequence; seq++ {
		publish(t, js, "notifications.rollback-fixture", []byte("{}"))
	}
	wake := publishWakeTestFact(t, js, wakeTestPrivate, "wake-that-succeeds")
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	writeWakeTrustRecord(t, spec.WakeTrustFile, prior)
	if _, err := wakeTrustFor(ctx, testpg.ForProject(pool), prior.Project, spec.WakeTrustFile, info, true, true); err != nil {
		t.Fatal(err)
	}
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeRollbackRecord(prior, before.Sequence))
	stored, err := stream.GetMsg(ctx, wake.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		for _, generation := range []int64{1, 2} {
			if _, err := records.NoteFailure(ctx, tx, record.IntakeMessage{
				Project: spec.Project, Consumer: wakeTestProject, Subject: wakeTestPrivate,
				StreamSeq: wake.Sequence, StoredAt: stored.Time, WakeStreamID: wakeTestStreamID,
				WakeRecordGeneration: generation, Payload: stored.Data,
			}, 1, "prior failed delivery", spec.Clock.Now()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	readers := openIntake(t, js, pool, spec)
	if p := readers.projectWake.Load(); p == nil || p.trust.RecordGeneration != 2 {
		t.Fatal("the test must open the generation-2 project reader")
	}
	applied := make(chan string, 1)
	runConsumers(t, readers, wakeTestHandler(applied))
	requireWakeTestFact(t, applied, "wake-that-succeeds")
	assertAcknowledgedThrough(t, stream, wakeTestProject, wake)
	if rows := intakeRecords(t, pool); len(rows) != 0 {
		t.Fatalf("successful project wake delivery left open failures: %+v", rows)
	}
}

func TestWakeSweepReportsObsoleteFailuresButNotDuplicates(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	registerCaptureController(t, pool)
	clock := newSweepClock()
	spec := consumerSpec(&lockedBuffer{})
	spec.Clock = clock
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	for range 4 {
		publish(t, js, "notifications.rollback-fixture", []byte("{}"))
	}
	past := publishWakeTestFact(t, js, wakeTestPrivate, "lost-before-restore")
	aged := publishWakeTestFact(t, js, wakeTestPrivate, "expired-after-restore")
	covered := publishWakeTestFact(t, js, wakeTestPrivate, "already-tracked-by-generation-two")
	passed := publishWakeTestFact(t, js, wakeTestPrivate, "handled-after-restore")
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prior := wakeTestRecord(4)
	writeWakeTrustRecord(t, spec.WakeTrustFile, prior)
	if _, err := wakeTrustFor(ctx, testpg.ForProject(pool), spec.Project, spec.WakeTrustFile, info, true, true); err != nil {
		t.Fatal(err)
	}
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeRollbackRecord(prior, 1))

	seed := func(seq uint64, when time.Time, streamID string, generation int64) record.IntakeFailure {
		t.Helper()
		var failure record.IntakeFailure
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			failure, err = record.NewStore().NoteFailure(ctx, tx, record.IntakeMessage{
				Project: spec.Project, Consumer: wakeTestProject, Subject: wakeTestPrivate, StreamSeq: seq,
				StoredAt: when, WakeStreamID: streamID, WakeRecordGeneration: generation, Payload: []byte("{}"),
			}, 1, "a wake failed", clock.Now())
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return failure
	}
	storedTime := func(seq uint64) time.Time {
		t.Helper()
		got, err := stream.GetMsg(ctx, seq)
		if err != nil {
			t.Fatal(err)
		}
		return got.Time
	}
	lost := []record.IntakeFailure{
		seed(past.Sequence, storedTime(past.Sequence).Add(-time.Hour), wakeTestStreamID, 1),
		seed(aged.Sequence, storedTime(aged.Sequence), wakeTestStreamID, 1),
		seed(passed.Sequence+100, clock.Now(), "superseded-stream-id", 1),
	}
	stored := storedTime(covered.Sequence)
	oldCovered := seed(covered.Sequence, stored, wakeTestStreamID, 1)
	active := seed(covered.Sequence, stored, wakeTestStreamID, 2)
	for _, seq := range []uint64{past.Sequence, aged.Sequence} {
		if err := stream.DeleteMsg(ctx, seq); err != nil {
			t.Fatal(err)
		}
	}
	readers := openIntake(t, js, pool, spec)
	p := readers.projectWake.Load()
	if p == nil || p.trust.RecordGeneration != 2 {
		t.Fatal("fixture did not open the generation-2 reader")
	}
	for _, seq := range []uint64{covered.Sequence, passed.Sequence} {
		message, err := p.consumer.Next(jetstream.FetchMaxWait(testwait.Remaining(t)))
		if err != nil {
			t.Fatal(err)
		}
		meta, err := message.Metadata()
		if err != nil || meta.Sequence.Stream != seq {
			t.Fatalf("broker delivered %+v, %v; want sequence %d", meta, err, seq)
		}
		if err := message.DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
	}
	assertAcknowledgedThrough(t, stream, wakeTestProject, passed)
	sweep := readers.failureSweep()
	sweep.project = p
	sweep.names = []string{wakeTestProject}
	clock.step()
	sweep.pass(ctx)
	if notices, count := giveUpNotices(t, pool); notices != 0 || count != 0 {
		t.Fatalf("first pass sent %d notices for %d failures", notices, count)
	}
	clock.step()
	seed(covered.Sequence, stored, wakeTestStreamID, 2)
	clock.step()
	sweep.pass(ctx)
	rows := make(map[int64]record.IntakeFailure)
	for _, row := range intakeRecords(t, pool) {
		rows[row.ID] = row
	}
	for _, want := range lost {
		if got := rows[want.ID]; got.GiveUpReason != record.GiveUpConsumerMovedPast || got.NoticeID == 0 {
			t.Fatalf("the wake sweep hid obsolete failure %d: %+v", want.ID, got)
		}
	}
	for _, want := range []record.IntakeFailure{oldCovered, active} {
		if got := rows[want.ID]; got.ID != want.ID || got.GivenUp() {
			t.Fatalf("the wake sweep gave up the still-tracked wake early: %+v", got)
		}
	}
	if notices, count := giveUpNotices(t, pool); notices != 1 || count != len(lost) {
		t.Fatalf("got %d notices for %d failures, want 1 notice for %d", notices, count, len(lost))
	}
}
