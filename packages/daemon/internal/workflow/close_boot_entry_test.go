package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The boot writes no entry of a close: the one-time stamp of each issue that waited before this
// release, with no entry of its generation, is the store migration 20261218183712's, run once at
// the upgrade (the owner's direction of 2026-12-16 on INFRA-3570: a one-time conversion is a
// migration, not application code; Cores/Close/Rules.lean's Migrated is what it writes, and Loaded
// the contract those rows meet). An issue in verifying whose stored wait is missing, which no
// migrated database holds, boots with its stored wait still missing, and a read of its generation
// that passes every check closes nothing, since no entry stands for the read to begin after.
func TestTheBootWritesNoEntryOfAClose(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	answer, err := json.Marshal(answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	if err != nil {
		t.Fatal(err)
	}
	before := rig.now.Add(time.Minute).Truncate(time.Microsecond)
	rig.now = before.Add(time.Minute)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "update issues set close_wait = null where key = $1", waitRoot); err != nil {
			return err
		}
		_, err := record.NewStore().PutCheckRead(t.Context(), tx, record.CheckRead{Issue: waitRoot, Generation: waitGeneration, ReadAt: before,
			Answer: answer, RecordedAt: before})
		return err
	})

	rig.fact(intake.DaemonBooted{Boot: 1})
	if entered, generation := storedEntry(t, rig, waitRoot); !entered.IsZero() || generation != 0 {
		t.Fatalf("%s's stored entry after the boot = %s in generation %d, want none: only the migration stamps one", waitRoot, entered, generation)
	}
	rig.stands(waitRoot, phase.Verifying, "testing")
	notClosedByItself(t, rig, waitRoot)
}

// storedEntry is key's stored entry and the generation it was stamped in, as the row's JSON holds
// them.
func storedEntry(t *testing.T, rig *waitRig, key string) (time.Time, uint64) {
	t.Helper()
	var stored struct {
		Entered           time.Time `json:"entered"`
		EnteredGeneration uint64    `json:"enteredGeneration"`
	}
	if raw := rig.issue(key).CloseWait; len(raw) > 0 {
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatal(err)
		}
	}
	return stored.Entered, stored.EnteredGeneration
}
