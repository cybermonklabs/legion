package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// closeEntryMigration is the store migration that stamps, once at the upgrade, the entry of each
// issue that waited before this release.
const closeEntryMigration = 20261221080954

// upgradeEntries runs closeEntryMigration's statement on the rig's database, as the upgrade does,
// its text as the migration set holds it.
func upgradeEntries(t *testing.T, rig *waitRig) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == closeEntryMigration {
			if _, err := rig.pool.Exec(t.Context(), migration.SQL); err != nil {
				t.Fatalf("run %s: %v", migration.Name, err)
			}
			return
		}
	}
	t.Fatalf("no migration has version %d", closeEntryMigration)
}

func TestAReadAfterTheUpgradesEntryClosesAnIssueThatWaitedBeforeIt(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	answer, err := json.Marshal(answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if err != nil {
		t.Fatal(err)
	}
	// The upgrade stamps the database's own moment, so the read before it and the clock after it
	// are of the wall clock too.
	before := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "update issues set close_wait = null where key = $1", waitRoot); err != nil {
			return err
		}
		_, err := record.NewStore().PutCheckRead(t.Context(), tx, record.CheckRead{Issue: waitRoot, Generation: waitGeneration, ReadAt: before,
			Answer: answer, RecordedAt: before})
		return err
	})
	upgradeEntries(t, rig)
	if entered, generation := storedEntry(t, rig, waitRoot); entered.Before(before) || generation != waitGeneration {
		t.Fatalf("%s's stored entry after the upgrade = %s in generation %d, want the upgrade's moment in generation %d", waitRoot, entered, generation, waitGeneration)
	}
	rig.now = time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	rig.fact(intake.ControllerTick{})
	rig.stands(waitRoot, phase.Verifying, "testing")
	notClosedByItself(t, rig, waitRoot)

	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}
