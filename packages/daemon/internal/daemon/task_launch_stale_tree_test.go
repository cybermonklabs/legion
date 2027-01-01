package daemon

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	queued, q := f.queuedInOwnTree(t)

	stopped, err := f.w.stopTaskIssueElsewhere(f.ctx, f.snapshot, custodyTestIssue, closingTreeMovedTo, f.w.outbox.readRuns(custodyTestIssue))
	testwait.Returns(t, "the ready worker to settle", f.m.Wait)
	stored := f.storedTree(t, queued)
	if err != nil || !stopped || closingTreeStops(f.r.rt, f.worker) != 0 || f.m.Claim().RunsNothing() ||
		q.Claim().Tree != custodyTestIssue || stored != custodyTestIssue {
		t.Fatalf("with tree %s read before %s moved the stop answered %t, %v; it stopped the ready worker %d times and the worker is %s; the queued claim is in tree %s, stored in tree %s; want the pass ended, no stop, the worker ready, and the claim and its row in tree %s",
			closingTreeMovedTo, custodyTestIssue, stopped, err, closingTreeStops(f.r.rt, f.worker), f.m.Claim().State, q.Claim().Tree, stored, custodyTestIssue)
	}
}

// The stop of a task issue's workers outside the tree a launch read, and the move of its claims that run
// nothing into that tree, each read where the issue is placed under the machine of the claim they act on,
// after any re-read of the launch. The launch read tree LEGION-210; the issue is placed in its own tree, where
// its ready worker and a queued claim are. The stop answers supervise.ErrStepLeft and stops nothing; the move
// answers supervise.ErrStepLeft and moves nothing.
func TestTheStopAndTheMoveOfATaskIssuesClaimsActOnlyWhileTheIssueIsPlacedInTheirTree(t *testing.T) {
	t.Parallel()
	f := newClosingTreeLaunch(t, closingTreeSetup{sameModel: true})
	queued, q := f.queuedInOwnTree(t)
	stands := f.w.placedIn(custodyTestIssue, closingTreeMovedTo)

	stopErr := f.w.outbox.stopElsewhereWhile(f.ctx, record.Issue{Key: custodyTestIssue, Tree: closingTreeMovedTo}, f.w.outbox.readRuns(custodyTestIssue), stands)
	testwait.Returns(t, "the ready worker to settle", f.m.Wait)
	if !errors.Is(stopErr, supervise.ErrStepLeft) || closingTreeStops(f.r.rt, f.worker) != 0 || f.m.Claim().RunsNothing() {
		t.Fatalf("the stop outside tree %s answered %v, stopped the ready worker %d times and left it %s; want supervise.ErrStepLeft, no stop and the worker ready",
			closingTreeMovedTo, stopErr, closingTreeStops(f.r.rt, f.worker), f.m.Claim().State)
	}
	moveErr := retreeDormantClaims(f.ctx, f.w.outbox.claimsOfIssue(custodyTestIssue), closingTreeMovedTo, stands)
	stored := f.storedTree(t, queued)
	if !errors.Is(moveErr, supervise.ErrStepLeft) || q.Claim().Tree != custodyTestIssue || stored != custodyTestIssue {
		t.Fatalf("the move into tree %s answered %v and left the queued claim in tree %s, stored in tree %s; want supervise.ErrStepLeft and the claim and its row in tree %s",
			closingTreeMovedTo, moveErr, q.Claim().Tree, stored, custodyTestIssue)
	}
}

func (f *closingTreeLaunch) queuedInOwnTree(t *testing.T) (claim.Token, *supervise.Machine) {
	t.Helper()
	queued, err := claim.AgentToken(f.r.project, custodyTestIssue, "queued-worker")
	if err != nil {
		t.Fatal(err)
	}
	q, _, err := createPinnedForTest(t, f.r.sup, f.ctx, supervise.Claim{Token: queued, Project: f.r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, TreeEpoch: f.m.Claim().TreeEpoch, Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	return queued, q
}
