package intake

import (
	"context"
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
	readers := openIntake(t, js, pool, spec)
	if readers.projectWake.Load() != nil || logLine(logs.String(), "awaiting retire") == "" {
		t.Fatalf("boot accepted the stale project durable, want awaiting retire:\n%s", logs)
	}
	if held := heldInfo(t, stream, wakeTestProject); held == nil || !held.Created.Equal(old.CachedInfo().Created) ||
		held.Config.OptStartSeq != prior.Sequence+1 || held.Delivered.Consumer != 0 {
		t.Fatalf("before retirement the original durable must still be held and unread: %+v", held)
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
	applied := make(chan string, 4)
	defer runConsumers(t, readers, wakeTestHandler(applied))()
	testwait.Eventually(t, "the daemon is running its project wake retry loop", func() bool {
		return logLine(logs.String(), "shared wake intake only; waiting to open the project wake durable") != ""
	})
	if held := heldInfo(t, stream, wakeTestProject); held == nil || !held.Created.Equal(old.CachedInfo().Created) {
		t.Fatalf("the old project durable must remain in place until the operator retires it: %+v", held)
	}
	// This is the operator's credential, not a delete by the daemon.
	if err := stream.DeleteConsumer(ctx, wakeTestProject); err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(projectWakeRetryInterval+spec.AckWait, testwait.Poll, func() bool {
		held := heldInfo(t, stream, wakeTestProject)
		return held != nil && !held.Created.Equal(old.CachedInfo().Created) && held.Config.OptStartSeq == first.Sequence
	}) {
		t.Fatal("the running daemon did not recreate the retired project wake durable within its next retry")
	}
	assertAcknowledgedThrough(t, stream, wakeTestProject, first)
	requireWakeTestFact(t, applied, "first-after-rollback")
	if held := heldInfo(t, stream, wakeTestProject); held == nil || held.Created.Equal(old.CachedInfo().Created) ||
		held.Config.OptStartSeq != first.Sequence {
		t.Fatalf("replacement durable must start after boundary %d: %+v", next.Sequence, held)
	}
	// Both copies carry one event ID; only a following shared-only wake may apply again.
	publishWakeTestFact(t, js, legionWakeSubject, "first-after-rollback")
	shared := publishWakeTestFact(t, js, legionWakeSubject, "shared-after-rollback")
	assertAcknowledgedThrough(t, stream, wakeTestShared, shared)
	requireWakeTestFact(t, applied, "shared-after-rollback")
	// Old stored failures can name a sequence that exists again after the rollback.
	// They are not evidence of a wake in the replacement generation.
	for range 2 {
		publish(t, js, "notifications.rollback-fixture", []byte("{}"))
	}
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
	if _, err := wakeTrustFor(ctx, p, prior.Project, path, info, true); err != nil {
		t.Fatal(err)
	}
	current := wakeRollbackRecord(prior, 3)
	writeWakeTrustRecord(t, path, current)
	if got, err := wakeTrustFor(ctx, p, prior.Project, path, info, true); err != nil || got.rejectedMount != nil {
		t.Fatalf("commit current generation: %+v, %v", got, err)
	}

	for _, row := range []struct {
		name   string
		record func() listenerwire.WakeTrustRecord
	}{
		{"same generation with different content", func() listenerwire.WakeTrustRecord { return wakeRollbackRecord(prior, 2) }},
		{"lower generation", func() listenerwire.WakeTrustRecord { return prior }},
		{"skipped generation", func() listenerwire.WakeTrustRecord {
			return wakeRollbackRecord(wakeRollbackRecord(current, 2), 1)
		}},
		{"wrong previous boundary", func() listenerwire.WakeTrustRecord {
			bad := wakeRollbackRecord(current, 2)
			bad.Supersedes.BoundarySeq++
			return bad
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			writeWakeTrustRecord(t, path, row.record())
			got, err := wakeTrustFor(context.Background(), p, prior.Project, path, info, true)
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
