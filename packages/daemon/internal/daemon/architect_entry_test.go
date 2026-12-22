package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A start that hands the architect a task of no phase entry carries no entry, so the claim's two
// entry numbers stand where the entry's own start left them, the turn that takes that task
// included (supervise.Claim.GivenEntry and ServedEntry). The architect's phases row stands with
// them: the record still names the entry it was handed and the work of it.
func TestTheArchitectEntryNumbersStandThroughAStartOfNoEntryTheArchitectConfirms(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	// The architect takes the work of the entry its admission raised, which is the premise: both
	// numbers stand on that entry.
	r.takeTheTask()
	entry := rolePhaseRow(t, r.pool, mainPathRoot, claim.RoleArchitect)
	if entry.Entry != 1 || entry.EntryTask == "" {
		t.Fatalf("the architect's row after its admission = entry %d carrying %q, want entry 1 carrying that entry's work",
			entry.Entry, entry.EntryTask)
	}
	if held := r.machine().Claim(); held.GivenEntry != 1 || held.ServedEntry != 1 {
		t.Fatalf("the architect's claim after it took entry 1's task was given entry %d and served entry %d, want both 1",
			held.GivenEntry, held.ServedEntry)
	}

	task := "Look at the root's record again before you answer anything."
	// The start row of that task, which runStarts runs as the supervise lane does.
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.key, record.SuperviseRequest{Op: "start", Tree: mainPathRoot,
		Role: claim.RoleArchitect, Generation: r.issue().Generation, Task: task}, time.Now().UTC()))
	r.runStarts()

	if pending := r.machine().Claim().Pending; pending == nil || pending.Task != task || pending.Entry != 0 {
		t.Fatalf("the architect's pending task after the start = %#v, want the start's own task of no entry", pending)
	}
	r.takeTheTask()

	if held := r.machine().Claim(); held.GivenEntry != 1 || held.ServedEntry != 1 {
		t.Fatalf("the architect's claim after the start's task was given entry %d and served entry %d, want both 1: a delivery of no entry moves neither",
			held.GivenEntry, held.ServedEntry)
	}
	after := rolePhaseRow(t, r.pool, mainPathRoot, claim.RoleArchitect)
	if after.Entry != entry.Entry || after.EntryTask != entry.EntryTask || !after.EntryRaisedAt.Equal(entry.EntryRaisedAt) {
		t.Fatalf("the architect's row after the start = entry %d, task %q, raised at %s; want the entry %d, task %q and moment %s it stood at",
			after.Entry, after.EntryTask, after.EntryRaisedAt, entry.Entry, entry.EntryTask, entry.EntryRaisedAt)
	}
}
