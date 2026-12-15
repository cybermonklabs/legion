package sessions_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// An allocation the sessions core holds for a park is kept until the work is safe and then given
// back (INFRA-3570 v51 R36; INFRA-6532 R9 slot_holders_justified): it leaves the operation only by a
// return_slot or to the issue's new run. Here the issue moves to backlog while a re-admitted park's
// restore is in flight, which keeps the run's allocation 8 for the park to come; the issue returns to
// the workflow, is admitted again as 9, and moves to backlog again while the restore is still in
// flight. Allocation 8 must stay with the operation or be given back; today the second move writes 9
// over it.
func TestABacklogMoveKeepsTheParkAllocationItHolds(t *testing.T) {
	t.Parallel()
	issue := func(at core.Time, status sessions.Status, pod string) sessions.Event {
		return sessions.NewIssueFacts(at, sessions.IssueFacts{Issue: "I", Status: status, Rank: 1, Owners: []string{"arch"}, Pod: pod})
	}
	op := func(s sessions.State) sessions.Op {
		i := slices.IndexFunc(s.Issues, func(i sessions.Issue) bool { return i.Key == "I" })
		return s.Issues[i].Op
	}
	l := sessions.Defaults()
	var s sessions.State
	var returned []int64
	apply := func(e sessions.Event) {
		var fx []sessions.Effect
		s, fx = sessions.Step(l, s, e)
		for _, x := range fx {
			if x.Kind == sessions.EffectReturnSlot && x.ReturnSlot.Issue == "I" {
				returned = append(returned, x.ReturnSlot.Admission)
			}
		}
	}
	for _, e := range []sessions.Event{
		issue(1, sessions.Workflow, "p"),
		sessions.NewPodSeen(1, sessions.PodSeen{Issue: "I", Pod: "p", PodUID: "u", Volume: "v"}),
		sessions.NewAdmitted(2, "I", 7),
		issue(3, sessions.Backlog, "p"),
	} {
		apply(e)
	}
	apply(sessions.NewSaved(4, sessions.Saved{Effect: op(s).Effect, OK: true}))
	apply(sessions.NewReleased(5, sessions.Released{Effect: op(s).Effect, Outcome: sessions.ReleaseReleased}))
	apply(issue(6, sessions.Workflow, ""))
	apply(sessions.NewAdmitted(7, "I", 8))
	if o := op(s); o.Kind != sessions.OpPark || o.Phase != sessions.PhaseRestoring {
		t.Fatalf("after the release and admission 8 the operation is %s in %s, want a park restoring", o.Kind, o.Phase)
	}
	apply(issue(8, sessions.Backlog, ""))
	if o := op(s); o.Then != sessions.OpPark || o.Admission != 8 {
		t.Fatalf("after the first move to backlog the operation keeps then %q and allocation %d, want park and 8", o.Then, o.Admission)
	}
	apply(issue(9, sessions.Workflow, ""))
	apply(sessions.NewAdmitted(10, "I", 9))
	apply(issue(11, sessions.Backlog, ""))
	for _, n := range []int64{8, 9} {
		if op(s).Admission != n && !slices.Contains(returned, n) {
			t.Errorf("after the second move to backlog allocation %d is neither the operation's (it holds %d) nor given back (returned %v)",
				n, op(s).Admission, returned)
		}
	}
}
