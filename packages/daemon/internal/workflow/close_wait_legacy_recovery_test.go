package workflow

import (
	"bytes"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A wait written by the previous release must recover to the actual stored wait before
// the transient failure, not to a newer representation captured before the legacy fixture.
func TestLegacyCountedWaitRecoversItsOriginalStoredState(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	answer := readTermsAnswer()
	rig.read(waitRoot, answer)

	legacy := rig.issue(waitRoot)
	stored := rig.stored(waitRoot)
	stored.Counted = false
	if err := putStoredWait(&legacy, stored); err != nil {
		t.Fatal(err)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutIssue(t.Context(), tx, legacy)
	})
	before := rig.issue(waitRoot).CloseWait
	rig.ranOut(waitRoot, "close_wait_publish")

	rig.failRead()
	rig.read(waitRoot, answer)
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Errorf("transient failure and recovery queued %d publications, want zero", got)
	}
	if after := rig.issue(waitRoot).CloseWait; !bytes.Equal(after, before) {
		t.Errorf("legacy wait did not recover its original stored state\nbefore: %s\nafter:  %s", before, after)
	}
}
