package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A leaf writes no status at its merge, so its testing waits for the first read of its checks. The
// merge itself queues that read, due at once: no tick or later event is needed for the leaf to show
// testing while its check has no pass.
func TestAMergedLeafShowsTestingAtTheReadItsMergeQueues(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	readsQueued(t, rig, 1)
	var due time.Time
	if err := rig.pool.QueryRow(t.Context(), `select next_at from outbox where issue = $1 and kind = 'close_read'`, waitRoot).Scan(&due); err != nil || due.After(rig.now) {
		t.Fatalf("the merge's close_read row is due at %v (read error: %v), want it due by the merge's moment %v", due, err, rig.now)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.statusWrites(waitRoot, "testing"); got != 1 {
		t.Fatalf("testing writes after the first read = %d, want 1", got)
	}
}
