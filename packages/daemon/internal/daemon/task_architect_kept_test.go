package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func architectsCancelledTask(t *testing.T, runs *taskway.Registry) *formerAgentRig {
	t.Helper()
	r := formerAgentIssue(t, "owner", runs)
	r.w.life = t.Context()
	r.former, r.machine = r.startTurn(t, 0)
	if role := r.machine.View().Claim.Role; role != claim.RoleArchitect {
		t.Fatalf("the task of the owner went to the role %s, want the architect", role)
	}
	r.snapshot.Tasks[0].Cancelled, r.snapshot.Tasks[0].LaunchReady = true, false
	return r
}

func (r *formerAgentRig) settle(t *testing.T) {
	t.Helper()
	if err := r.w.settleTaskDeliveries(t.Context(), r.snapshot); err != nil {
		t.Fatal(err)
	}
}

func (r *formerAgentRig) wantEnded(t *testing.T, ended bool, when string) {
	t.Helper()
	saved, _, err := r.st.LatestTaskLaunch(t.Context(), custodyTestIssue, "build", custodyTestAttempt)
	if err != nil {
		t.Fatal(err)
	}
	stopped := slices.ContainsFunc(r.rt.Calls(), func(c fake.Call) bool { return c.Method == "Stop" && c.Locator.Claim == r.former.Claim })
	if stopped != ended || (saved.EndedAt != nil) != ended {
		t.Fatalf("%s: the architect's process was stopped %t and its launch ended at %v, want both %t", when, stopped, saved.EndedAt, ended)
	}
}

func TestAPlanThatCancelsTheArchitectsTaskEndsItsProcessOnlyAfterItsTurn(t *testing.T) {
	t.Parallel()
	for name, runs := range map[string]*taskway.Registry{
		"the daemon delivered the task":              nil,
		"the architect reads its task from Dispatch": taskway.NewRegistry(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := architectsCancelledTask(t, runs)
			for range 2 {
				r.settle(t)
			}
			r.wantEnded(t, false, "in the architect's turn")
			if state := r.machine.View().Claim.State; state != supervise.StateWorking {
				t.Fatalf("the architect is %s after the cancellation, want it still in its turn", state)
			}
			r.endTurn(t, r.former)
			r.w.claimDurableState(r.machine.Claim(), supervise.StateIdle)
			if issue := testwait.Receive(t, "the read of the issue at the end of the turn", r.reads.read); issue != custodyTestIssue {
				t.Fatalf("the daemon read %s, want %s", issue, custodyTestIssue)
			}
			r.settle(t)
			r.wantEnded(t, true, "after the architect's turn")
		})
	}
}

func TestAStopOfTheIssueEndsTheArchitectOfACancelledTaskInItsTurn(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(*dispatch.WorkflowSnapshot){
		"a person parks the issue":       func(s *dispatch.WorkflowSnapshot) { s.Status = "backlog" },
		"the issue is closed":            func(s *dispatch.WorkflowSnapshot) { s.Open, s.Status = false, "done" },
		"the issue loses Legion's label": func(s *dispatch.WorkflowSnapshot) { s.Labeled = false },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := architectsCancelledTask(t, nil)
			stop(&r.snapshot)
			r.settle(t)
			r.wantEnded(t, true, "in the architect's turn")
		})
	}
}
