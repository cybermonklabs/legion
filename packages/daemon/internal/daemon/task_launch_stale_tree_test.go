package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A task launch that read its issue's tree before the issue moved ends no worker of the issue and moves no
// claim of it, and its pass ends, so the next pass reads the tree the issue moved to. The launch read tree
// LEGION-210; the issue is now placed in its own tree, where its ready worker and a queued claim are. A stop
// of the workers outside the tree the launch read would end that worker and move the claim to tree LEGION-210.
func TestATaskLaunchThatReadItsIssuesTreeBeforeTheIssueMovedEndsAndMovesNoWorkerOfIt(t *testing.T) {
	t.Parallel()
	f := newClosingTreeLaunch(t, closingTreeSetup{sameModel: true})
	queued, err := claim.AgentToken(f.r.project, custodyTestIssue, "queued-worker")
	if err != nil {
		t.Fatal(err)
	}
	q, _, err := createPinnedForTest(t, f.r.sup, f.ctx, supervise.Claim{Token: queued, Project: f.r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, TreeEpoch: f.m.Claim().TreeEpoch, Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}

	stopped, err := f.w.stopTaskIssueElsewhere(f.ctx, f.snapshot, custodyTestIssue, closingTreeMovedTo)
	testwait.Returns(t, "the ready worker to settle", f.m.Wait)
	stored := f.storedTree(t, queued)
	if err != nil || !stopped || closingTreeStops(f.r.rt, f.worker) != 0 || f.m.Claim().RunsNothing() ||
		q.Claim().Tree != custodyTestIssue || stored != custodyTestIssue {
		t.Fatalf("with tree %s read before %s moved the stop answered %t, %v; it stopped the ready worker %d times and the worker is %s; the queued claim is in tree %s, stored in tree %s; want the pass ended, no stop, the worker ready, and the claim and its row in tree %s",
			closingTreeMovedTo, custodyTestIssue, stopped, err, closingTreeStops(f.r.rt, f.worker), f.m.Claim().State, q.Claim().Tree, stored, custodyTestIssue)
	}
}
