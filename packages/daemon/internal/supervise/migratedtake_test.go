package supervise

import (
	"strings"
	"testing"
)

// A take whose turn is over, on a plugin that names its task's number, is taken back with the
// note a cut turn gets when a relaunch lets its process go: only a report naming the number
// finishes such a task, and the end of a run says nothing of whose run it was. The process the
// relaunch starts takes it again behind that note. The relaunch is a repoint whose observation
// says the daemon's own API moved, which no report can reach, so it is not held for the report
// as every other stale address is after the take's turn ended (rule two of T3, holdReplacement).
//
// The negative control is the end frame finishing it whatever the contract (interrupted's gate
// before this change): the task is finished, and the new process is handed nothing.
func TestRelaunchTakesBackACurrentPluginsTakeWhoseTurnIsOverWithItsNote(t *testing.T) {
	h := newTakeHarnessOf(t, queuedClaim(), currentPlugin)
	h.reach(StateReady)
	h.takesTurnEndsWithItsReportToCome()
	number := h.pending().Number
	h.reportActivity()

	h.observeMovedDaemonAPI()

	if p := h.pending(); p.taken() || !p.Interrupted || p.Number != number {
		t.Fatalf("the task after the relaunch is %+v, want task %d taken back with the note of a cut turn", p, number)
	}
	h.relaunched()
	again := h.wantPrompts(2)[1]
	if again.Number != number {
		t.Fatalf("the new process took %+v, want task %d", again, number)
	}
	wantSays(t, again.Message, saysTaskTurn)
	if !strings.HasSuffix(again.Message, "review the pull request") {
		t.Fatalf("the new process took %q, want task %d behind the word of its cut turn", again.Message, number)
	}
}
