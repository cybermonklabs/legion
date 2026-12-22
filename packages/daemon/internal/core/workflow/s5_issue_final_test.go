package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// S5 (INFRA-3570, s5-plan.md:74,103): a merge recheck that names no task is the issue-final decision
// the engine asks where no task stands at its merge. Task a took its merge early (done, with its
// taken merge o/r#7) and no other selected task is left: the issue enters verifying over a, with no
// take, and nothing else. Where the close is held, the decision says so (merge_waiting) and tells
// no one. Where a selected task is unfinished, still at its merge among them, where no task took a
// merge, and where the issue already has an own state (verifying, done), it decides nothing. The
// state is the same after the step in every case: the runner writes the move.
//
// The fault it catches: a recheck that names no task deciding nothing (mergeRecheck before
// issueFinal), under which an issue whose last selected task was cancelled after an early take
// never enters verifying.
func TestARecheckNamingNoTaskDecidesTheIssueFinalMove(t *testing.T) {
	t.Parallel()
	takenEarly := func(s *State) {
		s.Tasks[0].State, s.Tasks[0].TakenMerge, s.OpenRuns = TaskDone, s5Key7, nil
	}
	for _, tc := range []struct {
		name   string
		change func(*State)
		want   []Effect
	}{
		{name: "the last selected task took its merge early", change: takenEarly,
			want: []Effect{{ID: 1, Kind: EffectEnterVerifying, Step: StepRecord{Task: "a"}}}},
		{name: "a link or the boot holds the close", change: func(s *State) { takenEarly(s); s.CloseHeld = true },
			want: []Effect{{ID: 1, Kind: EffectMergeWaiting}}},
		{name: "a sibling still runs", change: func(s *State) { takenEarly(s); s.Tasks = append(s.Tasks, s5Sibling()) }},
		{name: "a sibling still runs, the close held", change: func(s *State) {
			takenEarly(s)
			s.CloseHeld = true
			s.Tasks = append(s.Tasks, s5Sibling())
		}},
		{name: "the task still stands at its merge"},
		{name: "no task took a merge", change: func(s *State) { takenEarly(s); s.Tasks[0].TakenMerge = PullRequestKey{} }},
		{name: "the issue already verifies", change: func(s *State) { takenEarly(s); s.OwnState = "verifying" }},
		{name: "the issue is done", change: func(s *State) { takenEarly(s); s.OwnState = "done" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := s5MergeStanding()
			if tc.change != nil {
				tc.change(&s)
			}
			want := slices.Clone(tc.want)
			for i := range want {
				want[i].ID = s.LastEffect + core.EffectID(i+1)
			}
			next, effects := s5Step(t, s, NewPullRequest(300, PullRequestEvent{Cause: CauseMergeRecheck}))
			if !reflect.DeepEqual(effects, want) && (len(effects) != 0 || len(want) != 0) {
				t.Fatalf("the issue-final recheck emitted %+v (kinds %v), want %+v", effects, effectKinds(effects), want)
			}
			if !slices.EqualFunc(next.Tasks, s.Tasks, func(a, b Task) bool { return reflect.DeepEqual(a, b) }) || next.CloseHeld != s.CloseHeld ||
				!reflect.DeepEqual(next.Owed, s.Owed) || !reflect.DeepEqual(next.OpenRuns, s.OpenRuns) {
				t.Fatalf("the issue-final recheck changed the tasks to %+v, owed %+v, open runs %+v; want them as they were", next.Tasks, next.Owed, next.OpenRuns)
			}
		})
	}
}
