package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The admission pass writes when a slot holder began to wait on another issue while it keeps its
// slot (record.Slot.WaitsSince), the time the slots reading dates the holder state `issue` by: the
// pass's clock at the pass whose judgement first finds the holder waiting, kept by every later
// pass while the wait stands, and cleared by the pass that finds it ended. Under the daemon's own
// rule (record.MainRule) a holder past its review whose approval binds its slot keeps that slot
// through a link wait, which is what makes it a holder that waits; a holder that waits on nothing
// is marked nothing.
func TestAHolderThatKeepsItsSlotThroughAWaitIsMarkedWhenTheWaitBegan(t *testing.T) {
	t.Parallel()
	const merging, working, blocker = "LEGION-1", "LEGION-2", "LEGION-9"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	slottedRoot(t, pool, merging, phase.Merging, "in_progress", "a", 0, blocker)
	slottedRoot(t, pool, working, phase.Implementing, "in_progress", "b", 1)
	seedMirror(t, pool, blocker, "in_progress")

	waitsSince := func() map[string]*time.Time {
		t.Helper()
		marks := map[string]*time.Time{}
		for _, slot := range slots(t, pool) {
			marks[slot.Issue] = slot.WaitsSince
		}
		return marks
	}
	began := fixedNow
	tick(t, pool, admission, "tick-1")
	if marks := waitsSince(); len(marks) != 2 || marks[merging] == nil || !marks[merging].Equal(began) || marks[working] != nil {
		t.Fatalf("after the first pass the slots' waits read %v, want %s waiting since %s and %s waiting on nothing", marks, merging, began, working)
	}

	admission.now = func() time.Time { return fixedNow.Add(time.Hour) }
	tick(t, pool, admission, "tick-2")
	if marks := waitsSince(); marks[merging] == nil || !marks[merging].Equal(began) {
		t.Fatalf("a later pass left %s's wait %v, want the moment it began, %s", merging, marks[merging], began)
	}

	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: blocker,
			Project: testProject, Seq: 2, Status: record.Carry("done")}); err != nil {
			t.Fatalf("finish %s on the mirror: %v", blocker, err)
		}
	})
	tick(t, pool, admission, "tick-3")
	if marks := waitsSince(); len(marks) != 2 || marks[merging] != nil {
		t.Fatalf("after its blocker finished the slots' waits read %v, want %s waiting on nothing", marks, merging)
	}
}
