package workflow

import (
	"reflect"
	"testing"
)

func TestAReviewCompletionCannotReturnAPassedTask(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		state TaskState
	}{
		{name: "a passed task off main", state: TaskPassed},
		{name: "control: a running task", state: TaskRunning},
	} {
		start := with(atReviewing("", ""), func(s *State) {
			s.Tasks[0].State = c.state
			s.PullRequest.State, s.PullRequest.Head = PullRequestOpen, "h2"
			s.Tasks[0].PullState, s.Tasks[0].PullHead = PullRequestOpen, "h2"
		})
		got, effects := Step(start, NewReport(300, reviewerCompletion(VerdictFail)))
		a := got.Tasks[0]
		if c.state == TaskPassed {
			if refusalOf(effects) == "" || !reflect.DeepEqual(got.Tasks, start.Tasks) || !reflect.DeepEqual(got.Rows, start.Rows) {
				t.Errorf("%s: tasks=%+v, rows=%+v, effects=%v; want refusal with no task or review decision change",
					c.name, got.Tasks, got.Rows, effectKinds(effects))
			}
		} else if a.At != 2 || a.State != TaskRunning || !endsFailed(effects) {
			t.Errorf("%s: task=%+v, effects=%v; want return to implementation with a failed review", c.name, a, effectKinds(effects))
		}
	}
}
