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

func TestTheArchitectsTaskOfANewPlanRunsAfterTheTurnThatRegisteredThePlan(t *testing.T) {
	t.Parallel()
	for name, runs := range map[string]*taskway.Registry{
		"the daemon delivered the task":              nil,
		"the architect reads its task from Dispatch": taskway.NewRegistry(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := architectsCancelledTask(t, runs)
			take, err := r.st.ReserveTaskTake(t.Context(), custodyTestIssue, "docs", 5)
			if err != nil || r.st.RecordTaskTake(t.Context(), take, formerAgentOtherAttempt) != nil {
				t.Fatalf("take the task of the new plan: %v", err)
			}
			r.snapshot.Attempts = append(r.snapshot.Attempts, dispatch.WorkflowAttempt{ID: formerAgentOtherAttempt, TaskKey: "docs", TeamRun: r.team, Current: true,
				Definition: dispatch.WorkflowTask{ID: "docs", Role: "implementer", Agent: "owner"}, Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: &stopReplacementPlacement}}})
			r.snapshot.Tasks = append(r.snapshot.Tasks, dispatch.WorkflowTaskSlot{Key: "docs", TeamRun: r.team, Attempt: formerAgentOtherAttempt, LaunchReady: true, ReadinessRevision: 6})
			for range 2 {
				if err := r.run(t, 1); err != nil {
					t.Fatal(err)
				}
			}
			r.wantEnded(t, false, "in the architect's turn")
			r.endTurn(t, r.former)
			for range 2 {
				if err := r.run(t, 1); err != nil {
					t.Fatal(err)
				}
			}
			r.wantEnded(t, true, "after the architect's turn")
			calls := r.rt.Calls()
			starts := slices.IndexFunc(calls, func(c fake.Call) bool {
				return c.Spec.Claim == r.former.Claim && c.Spec.Generation > r.former.ProcessGeneration
			})
			stops := slices.IndexFunc(calls, func(c fake.Call) bool { return c.Method == "Stop" && c.Locator.Claim == r.former.Claim })
			docs, _, err := r.st.LatestTaskLaunch(t.Context(), custodyTestIssue, "docs", formerAgentOtherAttempt)
			if err != nil || docs.EndedAt != nil || docs.ProcessGeneration <= r.former.ProcessGeneration || starts < stops {
				t.Fatalf("the architect's task of the new plan has the launch %+v, %v, with the old process stopped at call %d and a new one started at call %d, want it in a new process",
					docs, err, stops, starts)
			}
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
