package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAReplacedPhaseWorkerThatFinishedItsTaskInItsSessionIsGivenNothingWhenItsNewProcessIsReady(t *testing.T) {
	t.Parallel()
	rig, number := reportOwedRound(t, "")
	role := claim.RoleImplementer
	c := rig.claimOf(role)
	rig.handle(role, supervise.RequestTurnOutcome{Claim: c.Token, Generation: c.Generation, Sequence: 1, Task: number})
	rig.settleAll()
	finished := rig.claimOf(role)
	if finished.TaskWritten != number || finished.TaskFinished != number || finished.TaskFinishedSession != finished.Session || finished.Pending != nil {
		t.Fatalf("the worker finished %d of %d in %q, pending %+v; want task %d finished in its session %q",
			finished.TaskFinished, finished.TaskWritten, finished.TaskFinishedSession, finished.Pending, number, finished.Session)
	}
	rig.readiesAsTheBootBinds()
	rig.replacedAndBack(role)
	const readyGivesNothing = "workflow: a ready worker that finished its last task in this session is given nothing; its own reminder wakes it"
	testwait.Eventually(t, "the replaced worker's ready to be applied", func() bool {
		for _, row := range loggedLines(t, rig.logs.String(), readyGivesNothing) {
			if row["issue"] == podUpdateIssue && row["role"] == string(role) {
				return true
			}
		}
		return false
	})
	if starts := rig.starts(); len(starts) != 0 {
		t.Fatalf("replaced worker was queued starts %+v, want none", starts)
	}
	rig.drain()
	rig.settle(role)
	if c := rig.claimOf(role); c.Pending != nil || c.TaskWritten != number || c.Session != finished.Session {
		t.Fatalf("replaced worker holds %+v, wrote %d in %q; want no task past %d in %q", c.Pending, c.TaskWritten, c.Session, number, finished.Session)
	}
}
