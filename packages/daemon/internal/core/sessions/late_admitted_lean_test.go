package sessions_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// An admission answer that arrives after its issue moved to backlog (R9: answers late, stale or
// never) is given back in the same step, and no issue outside the workflow holds an allocation but
// its park's. slot_holders_justified states it for the Lean copy; Cores/Sessions/Faults/LateAdmitted
// is today's rule refuting it.
func TestLateAdmittedToBacklogIssueIsReturned(t *testing.T) {
	t.Parallel()
	const issue = "INFRA-1"
	owners := []string{"INFRA-1/architect"}
	l := sessions.Defaults()
	var s sessions.State
	for _, e := range []sessions.Event{
		sessions.NewIssueFacts(1, sessions.IssueFacts{Issue: issue, Status: sessions.Workflow, Rank: 1, Owners: owners}),
		sessions.NewAdmitted(2, issue, 7),
		sessions.NewIssueFacts(3, sessions.IssueFacts{Issue: issue, Status: sessions.Backlog, Rank: 1, Owners: owners}),
	} {
		s, _ = sessions.Step(l, s, e)
	}
	s, effects := sessions.Step(l, s, sessions.NewAdmitted(4, issue, 8))

	returned := false
	for _, e := range effects {
		if e.Kind == sessions.EffectReturnSlot && e.ReturnSlot == (sessions.Admitted{Issue: issue, Admission: 8}) {
			returned = true
		}
	}
	if !returned {
		t.Errorf("the late allocation 8 was not given back in its step; effects %+v", effects)
	}
	is := s.Issues[0]
	if is.Status != sessions.Backlog {
		t.Fatalf("the issue left backlog: %+v", is)
	}
	if is.Admission != 0 {
		t.Errorf("the backlog issue holds allocation %d of its own", is.Admission)
	}
	if is.Op.Admission != 0 && is.Op.Kind != sessions.OpPark {
		t.Errorf("the backlog issue holds allocation %d with no park: %+v", is.Op.Admission, is.Op)
	}
}
