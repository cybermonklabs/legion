package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// A checkpoint whose message could not be read (its Dispatch event id unknown, 0) keeps the
// Dispatch cursor the epoch already holds: a repair reads the global log from that cursor, and a
// lost one would leave the repair no range of the log to read.
func TestACheckpointWithNoDispatchIDKeepsTheCursorTheEpochHolds(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	inTx(t, st, func(raw pgx.Tx) {
		tx := pg.FromRaw(raw, pg.ClassFacts)
		epoch := IntakeEpoch{Consumer: "legion-go-ACME-dispatch", Physical: "legion-go-ACME-dispatch", StreamCreated: at,
			ConsumerCreated: at, FilterGeneration: 1, StartSeq: 1, CheckpointSeq: 3, CheckpointTime: at, CheckpointDispatchID: 7}
		var err error
		epoch.Epoch, err = StartIntakeEpoch(ctx, tx, epoch)
		must(t, err)
		must(t, BindIntakeConsumer(ctx, tx, epoch))
		must(t, PutIntakeCheckpoint(ctx, tx, epoch.Consumer, epoch.Epoch, epoch.FilterGeneration, 4, at.Add(time.Second), 0))
		latest, found, err := LatestIntakeEpoch(ctx, tx, epoch.Consumer)
		must(t, err)
		if !found || latest.CheckpointSeq != 4 || latest.CheckpointDispatchID != 7 {
			t.Fatalf("the epoch after a checkpoint with no Dispatch id = %+v (found %t), want checkpoint 4 and the cursor 7 kept", latest, found)
		}
		must(t, PutIntakeCheckpoint(ctx, tx, epoch.Consumer, epoch.Epoch, epoch.FilterGeneration, 5, at.Add(2*time.Second), 9))
		latest, _, err = LatestIntakeEpoch(ctx, tx, epoch.Consumer)
		must(t, err)
		if latest.CheckpointDispatchID != 9 {
			t.Fatalf("the cursor after a checkpoint with Dispatch id 9 = %d, want 9", latest.CheckpointDispatchID)
		}
	})
}
