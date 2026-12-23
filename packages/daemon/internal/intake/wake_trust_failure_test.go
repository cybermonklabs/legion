package intake

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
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
	for _, row := range intakeRecords(t, pool) {
		if row.ID == first.ID && !row.GivenUp() {
			t.Fatal("replaying the wake left an open failure from the prior generation")
		}
	}
}
