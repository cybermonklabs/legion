package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheArchitectEntryNumbersStandThroughAStartOfNoEntry(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	before := len(r.hears())
	r.takeTheTask()
	entry := rolePhaseRow(t, r.pool, mainPathRoot, claim.RoleArchitect)
	if entry.Entry != 1 || entry.EntryTask == "" {
		t.Fatalf("the architect's row after its admission = entry %d carrying %q, want entry 1 carrying that entry's work",
			entry.Entry, entry.EntryTask)
	}
	if given := r.machine().Claim().GivenEntry; given != 1 {
		t.Fatalf("the architect's claim after it took entry 1's task was given entry %d, want 1", given)
	}

	task := "Look at the root's record again before you answer anything."
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.key, record.SuperviseRequest{Op: "start", Tree: mainPathRoot,
		Role: claim.RoleArchitect, Generation: r.issue().Generation, Task: task}, time.Now().UTC()))
	r.runStarts()
	if heard := r.hears()[before:]; len(heard) != 1 || heard[0] != task {
		t.Fatalf("the architect heard %q after the start, want the start's own task %q", heard, task)
	}
	r.takeTheTask()

	if given := r.machine().Claim().GivenEntry; given != 1 {
		t.Fatalf("the architect's claim after the start's task was given entry %d, want 1: a start of no entry does not move it", given)
	}
	after := rolePhaseRow(t, r.pool, mainPathRoot, claim.RoleArchitect)
	if after.Entry != entry.Entry || after.EntryTask != entry.EntryTask || !after.EntryRaisedAt.Equal(entry.EntryRaisedAt) {
		t.Fatalf("the architect's row after the start = entry %d, task %q, raised at %s; want the entry %d, task %q and moment %s it stood at",
			after.Entry, after.EntryTask, after.EntryRaisedAt, entry.Entry, entry.EntryTask, entry.EntryRaisedAt)
	}
}
