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

// An issue in verifying whose stored wait is missing, as a deploy can leave one, holds a read of
// its generation that passes every check, made before the boot. The boot stamps its entry, at the
// boot's own moment in the issue's generation (CL-18/20; Cores/Close/Rules.lean, bootStamp), so
// that read, from before the entry, closes nothing: with no entry, any read counted, and the old
// read closed the issue at the boot's judge. The read after the boot closes it on its checks. A
// second boot keeps the entry (boot_keeps).
func TestTheBootStampsTheEntryOfAnIssueInVerifyingThatHasNone(t *testing.T) {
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
	if got := rig.issue(waitRoot).CloseWait; len(got) != 0 {
		t.Fatalf("%s's stored wait = %s, want none: the case proves nothing", waitRoot, got)
	}

	rig.fact(intake.DaemonBooted{Boot: 1})
	booted := rig.now
	rig.stands(waitRoot, phase.Verifying, "testing")
	notClosedByItself(t, rig, waitRoot)
	entered, generation := storedEntry(t, rig, waitRoot)
	if !entered.Equal(booted) || generation != waitGeneration {
		t.Fatalf("%s's stored entry after the boot = %s in generation %d, want the boot's %s in generation %d", waitRoot, entered, generation, booted, waitGeneration)
	}

	rig.fact(intake.DaemonBooted{Boot: 2})
	if again, _ := storedEntry(t, rig, waitRoot); !again.Equal(booted) {
		t.Fatalf("%s's stored entry after a second boot = %s, want the first boot's %s kept", waitRoot, again, booted)
	}

	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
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
