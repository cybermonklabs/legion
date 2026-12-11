package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnUnreadableQueuedStartCountsAsAStartAndNoStop(t *testing.T) {
	t.Parallel()
	queued := record.QueuedSupervise{ID: 5, Unreadable: &record.Unreadable{Why: record.UnreadableCrit}, Age: 100 * time.Hour}
	run := record.RoleRun{Queued: []record.QueuedSupervise{queued}}
	root := record.Issue{Key: "LEGION-208"}
	if StopActs(queued.ID, queued.Request, 0, &root) {
		t.Error("unreadable row counted as a stop")
	}
	if !startActs(queued, 0, phase.Testing) {
		t.Error("unreadable row did not count as a start")
	}
	if startActs(queued, 5, phase.Testing) {
		t.Error("unreadable row older than the stop counted as a start")
	}
	if StartFor(run, root, 1, phase.Testing) {
		t.Error("queued unreadable start allowed a second start")
	}
	if !queuedStart(run) {
		t.Error("queuedStart ignored the unreadable row")
	}
	if OwedEntry(run, root, 1) {
		t.Error("OwedEntry allowed a second start")
	}
	if !record.NewsStartQueued(run) {
		t.Error("NewsStartQueued ignored the unreadable row")
	}
	if !retroWakeQueued(run) {
		t.Error("retroWakeQueued ignored the unreadable row")
	}
	if got := ArchitectRelaunchOf(run, root, time.Time{}, time.Now()); got != RelaunchNext {
		t.Errorf("an old unreadable start is %v, want it to remain queued", got)
	}
}
