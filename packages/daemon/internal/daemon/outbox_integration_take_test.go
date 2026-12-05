package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAWorkflowTaskIsDroppedAfterTheSecondWaitTakesItBack(t *testing.T) {
	t.Parallel()
	rig, values := newTakeIssueRig(t)
	runner, issue := taskOutbox(t, rig.sup, phase.Implementing, "in_progress")
	rig.sup.deps.PhaseHolds = (&workflowRuntime{pool: runner.pool, records: runner.records}).phaseHolds
	const secondWait = time.Minute
	clock := &heldClock{at: time.Now()}
	rig.sup.deps.Clock, rig.sup.deps.Timeouts.TurnStart = clock, secondWait
	_, m := rig.ready(claim.RoleImplementer, fake.NewConn())
	c := m.Claim()
	handleTaskEvent(t, m, supervise.StreamHello{Claim: c.Token, Generation: c.Generation, BacklogWhole: true})
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing, Task: "Continue work on the implementation."}, time.Now())
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	old := takeRequest(t, m, values)
	if a := takeValue(t, m, values); a.Outcome != supervise.TakeOutcomeAccepted {
		t.Fatalf("initial take = %+v, want accepted", a)
	}
	testwait.Eventually(t, "the second wait's timer to be armed", func() bool {
		live, _ := clock.armed(secondWait)
		return live == 1
	})
	if fired := clock.fire(secondWait); fired != 1 {
		t.Fatalf("turn start timers fired = %d, want one", fired)
	}
	testwait.Eventually(t, "the second wait to take back the task", func() bool {
		p := m.Claim().Pending
		return p != nil && p.Number == old.Number && p.ConfirmedAt.IsZero()
	})
	issue.Phase, issue.Status = phase.Testing, "testing"
	putOutboxIssue(t, runner.pool, runner.records, issue)
	if a := takeValue(t, m, values); a.Outcome != supervise.TakeOutcomeDropped || m.Claim().Pending != nil {
		t.Fatalf("retake of the old phase's task = %+v, pending %+v; want dropped with nothing held", a, m.Claim().Pending)
	}
}
