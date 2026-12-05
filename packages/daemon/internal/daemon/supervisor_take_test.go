package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/supervise/supervisetest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func newTakeIssueRig(t *testing.T) (*issueRig, *supervisetest.TaskValues) {
	t.Helper()
	rig := newIssueRig(t)
	values := supervisetest.NewTaskValues()
	rig.sup.deps.TaskValues = values
	rig.sup.deps.TaskTakeContract = rig.sup.deps.PluginContract
	rig.sup.deps.Timeouts.TurnStart = time.Minute
	rig.sup.deps.LockIssue = rig.sup.lockIssue
	return rig, values
}

func takeRequest(t *testing.T, m *supervise.Machine, values *supervisetest.TaskValues) supervise.RequestTake {
	t.Helper()
	c := m.Claim()
	value, ok := values.Value(c.Token)
	if !ok || c.Pending == nil || value.Number != c.Pending.Number {
		t.Fatalf("%s wrote no value for its held task: %+v, value %+v (found %t)", c.Token, c.Pending, value, ok)
	}
	return supervise.RequestTake{Claim: c.Token, Generation: c.Generation, Session: c.Session, Number: value.Number,
		Revision: supervise.TaskRevision{Epoch: value.Epoch, Revision: value.Revision}}
}

func takeValue(t *testing.T, m *supervise.Machine, values *supervisetest.TaskValues) supervise.TakeAnswer {
	t.Helper()
	ans, err := m.Take(t.Context(), takeRequest(t, m, values))
	if err != nil {
		t.Fatal(err)
	}
	return ans
}

func handleTaskEvent(t *testing.T, m *supervise.Machine, ev supervise.Event) {
	t.Helper()
	if err := m.Handle(t.Context(), ev); err != nil {
		t.Fatalf("handle %T: %v", ev, err)
	}
}

func TestAPhaseTaskWaitsForAnAcceptedTakeOnAnotherClaimOfItsIssue(t *testing.T) {
	t.Parallel()
	rig, values := newTakeIssueRig(t)
	implementer, writing := rig.ready(claim.RoleImplementer, fake.NewConn())
	tester, waiting := rig.ready(claim.RoleTester, fake.NewConn())
	handleTaskEvent(t, writing, supervise.RequestDeliver{Claim: implementer, Task: "implement the plan", ID: "outbox:1", Phase: phase.Implementing, Generation: 1})
	if a := takeValue(t, writing, values); a.Outcome != supervise.TakeOutcomeAccepted || writing.View().State != supervise.StateReady || !writing.View().InTurn() {
		t.Fatalf("implementer take = %+v, view %+v; want accepted and counted in a turn before its start", a, writing.View())
	}
	adoptions := rig.adoptions()
	handleTaskEvent(t, waiting, supervise.RequestDeliver{Claim: tester, Task: "test the branch", ID: "outbox:2", Phase: phase.Testing, Generation: 1})
	if a := takeValue(t, waiting, values); a.Outcome != supervise.TakeOutcomeRefused || a.Hold != supervise.HoldIssueInTurn {
		t.Fatalf("tester before the turn starts = %+v, want refused issue-in-turn", a)
	}
	handleTaskEvent(t, writing, supervise.StreamTurnStart{Claim: implementer})
	if a := takeValue(t, waiting, values); a.Outcome != supervise.TakeOutcomeRefused || a.Hold != supervise.HoldIssueInTurn || rig.adoptions() != adoptions {
		t.Fatalf("tester during the turn = %+v, adoptions = %d; want refused and %d adoptions", a, rig.adoptions(), adoptions)
	}
	old := takeRequest(t, waiting, values)
	rig.sup.post(implementer, supervise.StreamTurnEnd{Claim: implementer})
	rig.sup.post(implementer, supervise.RequestTurnOutcome{Claim: implementer, Generation: writing.View().Generation,
		Sequence: 1, Task: writing.Claim().Pending.Number})
	waitForNewTaskRevision(t, values, old)
	if a := takeValue(t, waiting, values); a.Outcome != supervise.TakeOutcomeAccepted || a.Text != "test the branch" || rig.adoptions() != adoptions+1 {
		t.Fatalf("tester after the turn = %+v, adoptions = %d; want accepted and %d adoptions", a, rig.adoptions(), adoptions+1)
	}
}

func waitForNewTaskRevision(t *testing.T, values *supervisetest.TaskValues, old supervise.RequestTake) {
	t.Helper()
	testwait.Eventually(t, "the held task to be offered at a new revision", func() bool {
		v, ok := values.Value(old.Claim)
		return ok && v.Number == old.Number && (v.Epoch != old.Revision.Epoch || v.Revision != old.Revision.Revision)
	})
}
