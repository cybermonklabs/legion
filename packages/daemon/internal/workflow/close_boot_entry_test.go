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

// A boot must not substitute its own time for the migration's entry.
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
