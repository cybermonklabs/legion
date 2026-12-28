package daemon

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestARootThatLeavesDropsThePendingBasisSeedItsStepWaitedOn(t *testing.T) {
	t.Parallel()
	held := &outboxHold{}
	r := newPersonHandoverRig(t, 16)
	r.tune = func(o *overrides) { o.holdOutbox = held.holds }
	r.boot()
	recordOutboxWrites(t, r.pool)

	run := r.pendingWorld([]string{"Harbour crane scheduler", "Port logistics overhaul"}, pendingOptions{place: ancestorLive})
	held.hold(run.root.Key, record.OutboxKindPendingBasisSeed)
	r.registerOn(run.basisRun)
	r.pendingRegistered(run.basisRun, run.ask, phase.Admitted)
	if seeds := r.outboxCount(run.root.Key, record.OutboxKindPendingBasisSeed); seeds != 1 {
		t.Fatalf("%s holds %d pending-basis seeds after its pending registration on %s, want the registration's one, held", run.root.Key, seeds, run.ask)
	}

	r.patch(run.root.Key, asPerson, map[string]any{"status": "backlog"})
	settled(t, r.d, "move "+run.root.Key+" out of the workflow on the person's backlog", func(s api.State) bool {
		issue := s.Issues[run.root.Key]
		return issue.Phase == phase.Done && issue.Status == "backlog"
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
