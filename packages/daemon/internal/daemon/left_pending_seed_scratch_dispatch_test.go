package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A root's leave drops the read of the ancestor's approval request its step waited on, on the
// whole daemon against a real scratch Dispatch: the person moves the root to icebox through
// Dispatch's own route (a backlog stops the root and keeps it in the workflow, R36 of
// dispatch://INFRA-3570/spec) while its spec step waits on the request and the registration's
// pending-basis seed waits to run. The leave ends the wait (workflow's leaveBases), so no step
// waits on the seed, and the leave's own transaction deletes it (workflow's dropUnreadRows), with
// one line naming the root and the request. The seed is held from the lanes throughout
// (outboxHold), so no run of it could have ended it instead.
func TestARootThatLeavesDropsThePendingBasisSeedItsStepWaitedOn(t *testing.T) {
	t.Parallel()
	held := &outboxHold{}
	r := newPersonHandoverRig(t, 16)
	r.tune = func(o *overrides) { o.holdOutbox = held.holds }
	r.boot()
	// The record of what the daemon writes to the outbox (writtenNotices, which pendingRegistered
	// reads) starts before any issue of the proof exists.
	recordOutboxWrites(t, r.pool)

	run := r.pendingWorld([]string{"Harbour crane scheduler", "Port logistics overhaul"}, pendingOptions{place: ancestorLive})
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	r.registerOn(run.basisRun)
	r.pendingRegistered(run.basisRun, run.ask, true, phase.Admitted)
	if seeds := r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed); seeds != 1 {
		t.Fatalf("%s holds %d pending-basis seeds after its pending registration on %s, want the registration's one, held", run.root.Key, seeds, run.ask)
	}

	r.patch(run.root.Key, asPerson, map[string]any{"status": "icebox"})
	settled(t, r.d, "move "+run.root.Key+" out of the workflow on the person's icebox", func(s api.State) bool {
		issue := s.Issues[run.root.Key]
		return issue.Phase == phase.Done && issue.Status == "icebox"
	})

	if seeds := r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed); seeds != 0 {
		t.Fatalf("%s holds %d pending-basis seeds after its leave, want none: its leave ended the wait on %s, so nothing reads the seed", run.root.Key, seeds, run.ask)
	}
	const droppedLine = "workflow: an issue that left the workflow drops the pending-basis seed no step waits on"
	dropped := slices.DeleteFunc(loggedMessages(t, r.logs.String(), droppedLine), func(line map[string]any) bool {
		return line["issue"] != run.root.Key
	})
	if len(dropped) != 1 || dropped[0]["ask"] != run.ask {
		t.Fatalf("the daemon logged %v for %s, want one %q naming %s", dropped, run.root.Key, droppedLine, run.ask)
	}
}
