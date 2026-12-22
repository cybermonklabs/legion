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

// S5 (INFRA-3570, s5-plan.md:74,103): the issue-final decision stands the verifying over a task that
// took its merge at its merge place, never over a task that holds only its witness that its work is
// on main. TakenMerge is that witness, not a record that the task's merge step ran (Task.TakenMerge):
// a hold ended on main (applyOnMain) and an early own merge (earlyOwnMerge) keep it wherever the
// task stands. Both tasks come from the core's own steps. Task m, the plan's merging task, takes the
// merge of o/r#7 at its merge place (6) while a sibling still works, so it stands done there with
// o/r#7 taken. Task a's line is [planning, implementing], with no merge step; its completion held at
// h2 ends on main when its own pull request #42 merges at h1, so a finishes done at its implementing
// step with #42 as its witness, and takes nothing. With m before a in plan order and every task
// finished, the issue enters verifying over m, not over a, the last task in plan order that holds a
// TakenMerge. The same holds where a stands done past a line that holds a merge step (At past its
// places: a merge line, but no merge place a took anything at). With a alone (the plan's merging
// task cancelled) no task took a merge at its merge place, and the decision decides nothing.
// Controls: m alone enters verifying over m; with the close held and a after m, merge_waiting.
//
// The fault it catches: issueFinal choosing the last done task that holds a TakenMerge, a witness
// alone, as the task the verifying stands over, so a task whose merge step never ran stands for the
// issue's merge.
func TestTheIssueFinalMoveStandsOverATakeAtItsMergePlaceAndNotAWitness(t *testing.T) {
	t.Parallel()
	taking := with(s5MergeStanding(), func(s *State) { s.Tasks = append(s.Tasks, s5Sibling()) })
	took, effects := s5Step(t, taking, s5MergeFact(CauseMergeRecheck, taking.PullRequest))
	s5RequireTake(t, effects, s5Key7)
	m := took.Tasks[0]
	if step, ok := stepAt(m, m.At); m.State != TaskDone || m.At != 6 || !ok || step.Phase != Merging || m.TakenMerge != s5Key7 {
		t.Fatalf("fixture: the take left m %s at %d with taken merge %+v; want it done at its merge 6, o/r#7 taken", m.State, m.At, m.TakenMerge)
	}
	m.ID = "m"

	witness := PullRequestKey{Repo: "acme/widgets", Number: 42}
	start := held()
	start.Tasks[0].Line = start.Tasks[0].Line[:2:2]
	merged := heldPullRequest("h1")
	merged.State = PullRequestMerged
	ended, effects := s5Step(t, start, pullRequestAt(300, merged, true))
	a := ended.Tasks[0]
	if a.State != TaskDone || a.At != 2 || Merges(a) || a.TakenMerge != witness || slices.Contains(effectKinds(effects), EffectTakeMerge) {
		t.Fatalf("fixture: the hold ended on main emitted %v and left a %s at %d (merges %t) with taken merge %+v; want it done at its implementing step 2 of a line with no merge, #42 its witness, nothing taken",
			effectKinds(effects), a.State, a.At, Merges(a), a.TakenMerge)
	}
	pastItsLine := a
	pastItsLine.Line = line()
	pastItsLine.At = int64(len(pastItsLine.Line)) + 1

	over := func(task string) []Effect {
		return []Effect{{Kind: EffectEnterVerifying, Step: StepRecord{Task: task}}}
	}
	for _, tc := range []struct {
		name      string
		tasks     []Task
		closeHeld bool
		want      []Effect
	}{
		{name: "a task with no merge step holds only its witness", tasks: []Task{m, a}, want: over("m")},
		{name: "a task done past its merge line holds only its witness", tasks: []Task{m, pastItsLine}, want: over("m")},
		{name: "the witness alone, the merging task cancelled", tasks: []Task{a}},
		{name: "the witness alone, past its merge line", tasks: []Task{pastItsLine}},
		{name: "control: the merging task alone", tasks: []Task{m}, want: over("m")},
		{name: "control: the close held", tasks: []Task{m, a}, closeHeld: true, want: []Effect{{Kind: EffectMergeWaiting}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := with(ended, func(s *State) { s.Tasks, s.CloseHeld = slices.Clone(tc.tasks), tc.closeHeld })
			want := slices.Clone(tc.want)
			for i := range want {
				want[i].ID = s.LastEffect + core.EffectID(i+1)
			}
			next, effects := s5Step(t, s, NewPullRequest(400, PullRequestEvent{Cause: CauseMergeRecheck}))
			if !reflect.DeepEqual(effects, want) && (len(effects) != 0 || len(want) != 0) {
				t.Fatalf("the issue-final recheck emitted %+v (kinds %v), want %+v", effects, effectKinds(effects), want)
			}
			if !slices.EqualFunc(next.Tasks, s.Tasks, func(a, b Task) bool { return reflect.DeepEqual(a, b) }) || next.CloseHeld != s.CloseHeld {
				t.Fatalf("the issue-final recheck changed the tasks to %+v; want them as they were", next.Tasks)
			}
		})
	}
}
