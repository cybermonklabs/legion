package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnUnreadableQueuedStartCountsAsAStartAndNoStop(t *testing.T) {
	t.Parallel()
	queued := record.QueuedSupervise{ID: 5, Unreadable: &record.Unreadable{Why: record.UnreadableCrit}, Age: 100 * time.Hour}
	run := record.RoleRun{Queued: []record.QueuedSupervise{queued}}
	root := record.Issue{Key: "LEGION-208"}
	empty := record.RoleRun{}
	if !StartFor(empty, root, 1, phase.Testing) || !OwedEntry(empty, root, claim.RoleTester, 1) ||
		empty.StartQueued() || queuedStartActs(empty, 0, phase.Testing) ||
		record.NewsStartQueued(empty) || retroWakeQueued(empty) ||
		ArchitectRelaunchOf(empty, root, time.Time{}, time.Now()) != RelaunchNone {
		t.Fatal("an empty run must not count as a queued start")
	}
	readable := record.QueuedSupervise{ID: 6, Request: record.SuperviseRequest{Op: "start", Role: claim.RoleTester, Phase: phase.Testing, Entry: 1}}
	readableRun := record.RoleRun{Queued: []record.QueuedSupervise{readable}}
	if !startActs(readable, 0, phase.Testing) || !queuedStartActs(readableRun, 0, phase.Testing) ||
		StartFor(readableRun, root, 1, phase.Testing) || OwedEntry(readableRun, root, claim.RoleTester, 1) {
		t.Fatal("a readable queued start must count")
	}
	if StopActs(queued.ID, queued.Request, 0, &root) {
		t.Error("unreadable row counted as a stop")
	}
	if !startActs(queued, 0, phase.Testing) {
		t.Error("unreadable row did not count as a start")
	}
	if startActs(queued, 5, phase.Testing) {
		t.Error("unreadable row older than the stop counted as a start")
	}
	if !queuedStartActs(run, 0, phase.Implementing) || queuedStartActs(run, 5, phase.Implementing) {
		t.Error("queuedStartActs must count an unreadable row only above the last stop")
	}
	if StartFor(run, root, 1, phase.Testing) {
		t.Error("queued unreadable start allowed a second start")
	}
	if !run.StartQueued() {
		t.Error("RoleRun.StartQueued ignored the unreadable row")
	}
	if OwedEntry(run, root, claim.RoleTester, 1) {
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
