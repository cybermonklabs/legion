package workflow

import (
	"slices"
	"testing"
)

func TestOnlyDefaultIntegrationWaitsForUnboundChildren(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		explicit bool
		several  bool
		merged   bool
		stacked  bool
		wantStep TaskState
		wantEnd  TaskState
	}{
		{name: "default", wantStep: TaskAwaitingChildren, wantEnd: TaskAwaitingChildren},
		{name: "owner one task", explicit: true, wantStep: TaskRunning, wantEnd: TaskRunning},
		{name: "owner several tasks", explicit: true, several: true, wantStep: TaskRunning, wantEnd: TaskRunning},
		{name: "own pull request merged", merged: true, wantStep: TaskRunning, wantEnd: TaskRunning},
		{name: "pull request merged into another issue", merged: true, stacked: true, wantStep: TaskAwaitingChildren, wantEnd: TaskAwaitingChildren},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, b := range []struct {
				name string
				s    State
				e    Event
				want TaskState
			}{
				{"next step", atTesting(), NewReport(200, testerPass()), tc.wantStep},
				{"last step", atReviewing(DecisionApproved, "h2"), NewReport(200, reviewerReport()), tc.wantEnd},
			} {
				s := b.s
				s.ExplicitPlan = tc.explicit
				s.OpenChildren = []OpenChild{{Key: "LEG-8", Status: "in_progress"}}
				s.Beneath = []string{"LEG-8"}
				if tc.several {
					s.Tasks = append(s.Tasks, Task{ID: "b", At: 1, State: TaskRunning,
						Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "other", Implements: true}}})
				}
				if tc.merged {
					s.PullRequest.State = PullRequestMerged
					s.PullRequest.MergedIntoIssueBase = tc.stacked
				}
				got, effects := Step(s, b.e)
				if got.Tasks[0].State != b.want || got.Tasks[0].At != s.Tasks[0].At+1 {
					t.Errorf("%s: task at %d in %s, want %d in %s; effects %+v",
						b.name, got.Tasks[0].At, got.Tasks[0].State, s.Tasks[0].At+1, b.want, effects)
				}
				if b.want == TaskAwaitingChildren {
					start := s.Tasks[0].Line[s.Tasks[0].At].Phase
					if got.ChildrenWait.Owner != "a" || got.ChildrenWait.Start != start ||
						!slices.Equal(got.ChildrenWait.Children, []string{"LEG-8"}) {
						t.Errorf("%s: saved child wait = %+v, want task a at %s for LEG-8", b.name, got.ChildrenWait, start)
					}
					if !slices.ContainsFunc(effects, func(e Effect) bool {
						return e.Kind == EffectAwaitChildren && e.Owe.Task == "a" && e.Owe.Phase == start
					}) {
						t.Errorf("%s: no persisted child wait is owed at %s", b.name, start)
					}
				} else if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectAwaitChildren && e.Owe.Task == "a" }) {
					t.Errorf("%s: task a owes a child wait for a start that should proceed: %+v", b.name, effects)
				}
			}
		})
	}
}
