package intake

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func wakeRollbackRecord(previous listenerwire.WakeTrustRecord, observed uint64) listenerwire.WakeTrustRecord {
	next := previous
	next.Sequence = observed
	next.RecordGeneration = max(1, previous.RecordGeneration) + 1
	next.Supersedes = &listenerwire.WakeTrustSupersedes{Generation: next.RecordGeneration - 1,
		BoundarySeq: previous.Sequence, ObservedLastSeq: observed, ReadAt: time.Now().UTC(), Reason: "stream-rollback"}
	return next
}

func TestRunningProjectWakeReaderDoesNotAdoptSupersessionWithoutRestart(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	publish(t, js, wakeTestPrivate, []byte("{}"))
	prior := wakeTestRecord(publish(t, js, wakeTestPrivate, []byte("{}")).Sequence)
	writeWakeTrustRecord(t, spec.WakeTrustFile, prior)
	applied := make(chan string, 2)
	stop := runConsumers(t, openIntake(t, js, pool, spec), wakeTestHandler(applied))
	original := publishWakeTestFact(t, js, wakeTestPrivate, "original-reader-live")
	assertAcknowledgedThrough(t, stream, wakeTestProject, original)
	requireWakeTestFact(t, applied, "original-reader-live")

	// A retained rollback observation can predate new publishes on the live stream.
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeRollbackRecord(prior, 1))
	if testwait.Holds(projectWakeRetryInterval+spec.AckWait+time.Second, 100*time.Millisecond, func() bool {
		var generation int64
		if err := pool.QueryRow(ctx, `select record_generation from wake_trust where project = $1 and stream_id = $2`,
			spec.Project, wakeTestStreamID).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		return generation != 1
	}) {
		t.Fatal("the running daemon adopted a replacement record without its initial restart")
	}
	var archived int
	if err := pool.QueryRow(ctx, `select count(*) from wake_trust_history where project = $1 and stream_id = $2`,
		spec.Project, wakeTestStreamID).Scan(&archived); err != nil || archived != 0 {
		t.Fatalf("changing the mount archived %d earlier boundaries without a restart: %v", archived, err)
	}
	later := publishWakeTestFact(t, js, wakeTestPrivate, "original-reader-after-mount")
	assertAcknowledgedThrough(t, stream, wakeTestProject, later)
	requireWakeTestFact(t, applied, "original-reader-after-mount")

	stop()
	restarted := openIntake(t, js, pool, spec)
	if restarted.projectWake.Load() != nil {
		t.Fatal("the restarted daemon read the stale durable")
	}
	var generation int64
	if err := pool.QueryRow(ctx, `select record_generation from wake_trust where project = $1 and stream_id = $2`,
		spec.Project, wakeTestStreamID).Scan(&generation); err != nil || generation != 2 {
		t.Fatalf("the restart did not commit the replacement: generation %d, %v", generation, err)
	}
}

func TestFixedWakeTrustWaitsForRetirementAfterAStreamRollback(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	for range 4 {
		publish(t, js, wakeTestPrivate, []byte("{"))
	}
	prior := wakeTestRecord(publish(t, js, wakeTestPrivate, []byte("{")).Sequence)
	writeWakeTrustRecord(t, spec.WakeTrustFile, prior)
	openIntake(t, js, pool, spec).Close()
	original := heldInfo(t, stream, wakeTestProject)
	if original == nil {
		t.Fatalf("the original project durable was not installed:\n%s", logs)
	}
	oldConfig := original.Config
	if _, err := pool.Exec(ctx, `insert into wake_ack_floors (consumer, stream_id, stream_seq) values ($1, $2, $3)`,
		wakeTestProject, wakeTestStreamID, int64(prior.Sequence)); err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteStream(ctx, notificationStream); err != nil {
		t.Fatal(err)
	}
	stream = testnats.CreateStream(t, js, wakeTestConfig())
	// The restored stream has the same identifier, but the old durable and its start survived.
	old, err := stream.CreateConsumer(ctx, oldConfig)
	if err != nil {
		t.Fatal(err)
	}
	before := publishWakeTestFact(t, js, wakeTestPrivate, "before-new-boundary")
	next := wakeRollbackRecord(prior, before.Sequence)
	writeWakeTrustRecord(t, spec.WakeTrustFile, next)
	first := publishWakeTestFact(t, js, wakeTestPrivate, "first-after-rollback")
	reports := []string{"first-after-rollback"}
	last := first
	for last.Sequence < oldConfig.OptStartSeq+1 {
		report := fmt.Sprintf("wake-after-rollback-%d", last.Sequence+1)
		last = publishWakeTestFact(t, js, wakeTestPrivate, report)
		reports = append(reports, report)
	}
	readers := openIntake(t, js, pool, spec)
	if readers.projectWake.Load() != nil || logLine(logs.String(), "awaiting retire") == "" {
		t.Fatalf("boot accepted the stale project durable, want awaiting retire:\n%s", logs)
	}
	if held := heldInfo(t, stream, wakeTestProject); held == nil || !held.Created.Equal(old.CachedInfo().Created) ||
		held.Config.OptStartSeq != prior.Sequence+1 || held.NumPending == 0 || held.Delivered.Consumer != 0 {
		t.Fatalf("the stale durable must have wakes available and no deliveries: %+v", held)
	}
	var boundary, generation, archived uint64
	if err := pool.QueryRow(ctx, `select boundary, record_generation from wake_trust where project = $1 and stream_id = $2`,
		spec.Project, wakeTestStreamID).Scan(&boundary, &generation); err != nil || boundary != next.Sequence || generation != 2 {
		t.Fatalf("new boundary before retirement = %d generation %d, %v; want %d/2", boundary, generation, err, next.Sequence)
	}
	if err := pool.QueryRow(ctx, `select boundary from wake_trust_history where project = $1 and stream_id = $2 and record_generation = 1`,
		spec.Project, wakeTestStreamID).Scan(&archived); err != nil || archived != prior.Sequence {
		t.Fatalf("archived boundary = %d, %v; want %d", archived, err, prior.Sequence)
	}
	applied := make(chan string, len(reports)+2)
	stop := runConsumers(t, readers, wakeTestHandler(applied))
	testwait.Eventually(t, "the daemon is running its project wake retry loop", func() bool {
		return logLine(logs.String(), "shared wake intake only; waiting to open the project wake durable") != ""
	})
	if testwait.Holds(projectWakeRetryInterval+time.Second, 100*time.Millisecond, func() bool {
		held := heldInfo(t, stream, wakeTestProject)
		return held == nil || !held.Created.Equal(old.CachedInfo().Created) || held.Delivered.Consumer != 0
	}) {
		t.Fatal("the running daemon read or replaced the stale durable before retirement")
	}
	// The changed file is a valid first supersession, but names a different boundary.
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeRollbackRecord(prior, 0))
	// A fresh lookup of that file locks the committed row to compare its contents. Hold the
	// row ourselves so that only an open using startup's cached record can finish the retry.
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	if err := lock.QueryRow(ctx, `select record_generation from wake_trust
		where project = $1 and stream_id = $2 for update`, spec.Project, wakeTestStreamID).Scan(&generation); err != nil || generation != 2 {
		t.Fatalf("lock the startup-authorized generation: got %d, %v", generation, err)
	}
	// This is the operator's credential, not a delete by the daemon.
	if err := stream.DeleteConsumer(ctx, wakeTestProject); err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(projectWakeRetryInterval+spec.AckWait, testwait.Poll, func() bool {
		held := heldInfo(t, stream, wakeTestProject)
		return held != nil && !held.Created.Equal(old.CachedInfo().Created) && held.Config.OptStartSeq == first.Sequence
	}) {
		t.Fatal("the running daemon did not recreate the retired project wake durable within its next retry while the authorized row was locked")
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertAcknowledgedThrough(t, stream, wakeTestProject, last)
	for _, report := range reports {
		requireWakeTestFact(t, applied, report)
	}
	replacement := heldInfo(t, stream, wakeTestProject)
	if replacement == nil || replacement.Created.Equal(old.CachedInfo().Created) || replacement.Config.OptStartSeq != first.Sequence {
		t.Fatalf("replacement durable must start after boundary %d: %+v", next.Sequence, replacement)
	}
	if err := pool.QueryRow(ctx, `select record_generation from wake_trust where project = $1 and stream_id = $2`,
		spec.Project, wakeTestStreamID).Scan(&generation); err != nil || generation != 2 {
		t.Fatalf("retry adopted a different wake generation: %d, %v; want the startup generation 2", generation, err)
	}
	// Both copies carry one event ID; only a following shared-only wake may apply again.
	publishWakeTestFact(t, js, legionWakeSubject, "first-after-rollback")
	shared := publishWakeTestFact(t, js, legionWakeSubject, "shared-after-rollback")
	assertAcknowledgedThrough(t, stream, wakeTestShared, shared)
	requireWakeTestFact(t, applied, "shared-after-rollback")
	// Old stored failures can name a sequence that exists again after the rollback.
	// They are not evidence of a wake in the replacement generation.
	oldFailure := storedGiveUpOf(t, pool, record.IntakeMessage{Project: spec.Project, Consumer: wakeTestProject,
		Subject: wakeTestPrivate, StreamSeq: prior.Sequence + 1, StoredAt: time.Now(), WakeStreamID: wakeTestStreamID,
		WakeRecordGeneration: 1, Payload: envelopeJSON(t, "old-failed-wake", "envoy",
			`{"kind":"agent_message","session":"real","at":1793610000000}`)}, 1)
	var replayed bool
	replay, err := NewGiveUps(readers.Records(), handlerFunc(func(_ context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		replayed = true
		return Result{}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := replay.Replay(ctx, record.IntakeSelector{ID: oldFailure.ID}, "operator")
	if err != nil || replayed || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != ReplayFailed {
		t.Fatalf("old-generation wake reached replay after its sequence was reused: %+v, %v", answer, err)
	}

	// A later deploy can reopen the confirmed generation without retiring it a second time.
	stop()
	if err := os.Remove(spec.WakeTrustFile); err != nil {
		t.Fatal(err)
	}
	reopened := openIntake(t, js, pool, spec)
	if reopened.projectWake.Load() == nil {
		t.Fatalf("a later restart did not reopen its own generation-2 durable:\n%s", logs)
	}
	runConsumers(t, reopened, wakeTestHandler(applied))
	later := publishWakeTestFact(t, js, wakeTestPrivate, "wake-after-later-restart")
	assertAcknowledgedThrough(t, stream, wakeTestProject, later)
	requireWakeTestFact(t, applied, "wake-after-later-restart")
	if held := heldInfo(t, stream, wakeTestProject); held == nil || !held.Created.Equal(replacement.Created) {
		t.Fatalf("a later restart changed the confirmed generation-2 durable: %+v", held)
	}
}

func TestWakeTrustRejectsBadGenerationTransitions(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	p := testpg.ForProject(pool)
	path := filepath.Join(t.TempDir(), "wake-trust.json")
	for range 5 {
		publish(t, js, wakeTestPrivate, []byte("{"))
	}
	info, err := stream.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prior := wakeTestRecord(5)
	writeWakeTrustRecord(t, path, prior)
	if _, err := wakeTrustFor(ctx, p, prior.Project, path, info, true, true); err != nil {
		t.Fatal(err)
	}
	current := wakeRollbackRecord(prior, 3)
	mismatched := wakeRollbackRecord(prior, 3)
	mismatched.Supersedes.BoundarySeq++
	writeWakeTrustRecord(t, path, mismatched)
	if got, err := wakeTrustFor(ctx, p, prior.Project, path, info, true, true); err != nil ||
		got.rejectedMount == nil || got.record.Sequence != prior.Sequence || got.record.RecordGeneration != 1 {
		t.Fatalf("a mismatched first rollback replaced the original record: %+v, %v", got, err)
	}
	writeWakeTrustRecord(t, path, current)
	if got, err := wakeTrustFor(ctx, p, prior.Project, path, info, true, true); err != nil || got.rejectedMount != nil {
		t.Fatalf("commit current generation: %+v, %v", got, err)
	}

	t.Run("a second restore leaves the accepted boundary in place", func(t *testing.T) {
		third := wakeRollbackRecord(current, 2)
		writeWakeTrustRecord(t, path, third)
		got, err := wakeTrustFor(ctx, p, prior.Project, path, info, true, true)
		if err != nil {
			t.Fatal(err)
		}
		var generation, boundary int64
		if err := pool.QueryRow(ctx, `select record_generation, boundary from wake_trust where project = $1 and stream_id = $2`,
			prior.Project, prior.StreamID).Scan(&generation, &boundary); err != nil {
			t.Fatal(err)
		}
		if generation != 2 || boundary != 3 {
			t.Fatalf("a second restore advanced the active record to generation %d at boundary %d; want generation 2 at boundary 3", generation, boundary)
		}
		if got.rejectedMount == nil || !sameWakeTrustRecord(got.record, current) {
			t.Fatalf("the loader did not refuse the second restore and keep the active record: %+v", got)
		}
		var histories int
		if err := pool.QueryRow(ctx, `select count(*) from wake_trust_history where project = $1 and stream_id = $2`,
			prior.Project, prior.StreamID).Scan(&histories); err != nil || histories != 1 {
			t.Fatalf("a second restore changed the history: %d rows, %v; want 1", histories, err)
		}
	})

	for _, row := range []struct {
		name   string
		record func() listenerwire.WakeTrustRecord
	}{
		{"same generation with different content", func() listenerwire.WakeTrustRecord { return wakeRollbackRecord(prior, 2) }},
		{"lower generation", func() listenerwire.WakeTrustRecord { return prior }},
		{"skipped generation", func() listenerwire.WakeTrustRecord {
			return wakeRollbackRecord(wakeRollbackRecord(current, 2), 1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			writeWakeTrustRecord(t, path, row.record())
			got, err := wakeTrustFor(context.Background(), p, prior.Project, path, info, true, true)
			if err != nil || got.rejectedMount == nil || !sameWakeTrustRecord(got.record, current) {
				t.Fatalf("bad generation transition was not refused with the current record retained: %+v, %v", got, err)
			}
			var histories int
			if err := pool.QueryRow(ctx, `select count(*) from wake_trust_history where project = $1 and stream_id = $2`,
				prior.Project, prior.StreamID).Scan(&histories); err != nil || histories != 1 {
				t.Fatalf("bad transition changed history: %d rows, %v; want 1", histories, err)
			}
		})
	}
}

func TestFreshWakeTrustRefusesASupersedingRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cutover(t, pool, consumernames.CutoverDone)
	js, stream, id := freshJetStream(t)
	logs := &lockedBuffer{}
	spec := freshSpec(t, logs, js)
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	const subject = "notifications.legion.capture.wake"
	publishWakeTestFact(t, js, subject, "before-boundary")
	boundary := publishWakeTestFact(t, js, subject, "original-boundary")
	prior := listenerwire.WakeTrustRecord{Project: spec.Project, Stream: notificationStream, StreamID: id, Sequence: boundary.Sequence}
	writeWakeTrustRecord(t, spec.WakeTrustFile, prior)
	openIntake(t, js, pool, spec).Close()
	current := selectionOf(t, pool, wakeTestProject).Current
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeRollbackRecord(prior, boundary.Sequence-1))
	applied := make(chan string, 1)
	defer runConsumers(t, openIntake(t, js, pool, spec), wakeTestHandler(applied))()
	if line := logLine(logs.String(), "mounted project wake trust record refused", "requires fixed consumer names"); line == "" {
		t.Fatalf("fresh naming did not report the refused supersession:\n%s", logs)
	}
	pending := publishWakeTestFact(t, js, subject, "after-refused-supersession")
	assertAcknowledgedThrough(t, stream, current, pending)
	requireWakeTestFact(t, applied, "after-refused-supersession")
	if got := selectionOf(t, pool, wakeTestProject).Current; got != current {
		t.Fatalf("fresh naming changed its reader from %q to %q", current, got)
	}
}
