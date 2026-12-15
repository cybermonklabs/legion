package plan

import (
	"reflect"
	"testing"
)

// The merge of a task that merges by itself ends that task alone while another task is
// unfinished, and is the issue's last only once every other task is finished. It closes the pull
// requests of the tasks it needs, directly or through others, and never those of another task
// that merges or of a task only that other task needs. A merge of a task that merges with
// another task's, or of a task the plan does not hold, changes nothing.
//
// The faults it catches: a first merge read as the issue's last (its control: Last read as true
// for every merge taken, under which the rows "a merges while b runs" and "b merges first" fail),
// and a merge that closes every other task's pull request as the one sink's did (its control:
// Closes read as every other task, under which the row "a merges while b runs" names b and c).
func TestTheMergeOfOneTaskEndsItAndTheLastEndsTheIssue(t *testing.T) {
	t.Parallel()
	// a needs c; b needs d; c is needed by a alone. a and b merge by themselves.
	tasks := func(finished ...string) MergeState {
		done := map[string]bool{}
		for _, id := range finished {
			done[id] = true
		}
		var s MergeState
		for _, task := range []MergeTask{{ID: "a", Needs: []string{"c"}}, {ID: "b", Needs: []string{"d"}}, {ID: "c"}, {ID: "d"}} {
			task.Finished = done[task.ID]
			s.Tasks = append(s.Tasks, task)
		}
		return s
	}
	for _, tc := range []struct {
		name    string
		state   MergeState
		merged  string
		next    MergeState
		effects MergeEffects
	}{
		{"a merges while b runs", tasks("c", "d"), "a", tasks("a", "c", "d"), MergeEffects{Takes: true, Closes: []string{"c"}}},
		{"b merges first", tasks("c", "d"), "b", tasks("b", "c", "d"), MergeEffects{Takes: true, Closes: []string{"d"}}},
		{"a merges after b", tasks("b", "c", "d"), "a", tasks("a", "b", "c", "d"), MergeEffects{Takes: true, Last: true, Closes: []string{"c"}}},
		{"a needed task's pull request merges", tasks("d"), "c", tasks("d"), MergeEffects{}},
		{"a task the plan does not hold", tasks("c", "d"), "z", tasks("c", "d"), MergeEffects{}},
		{"the one task of a plan of one", MergeState{Tasks: []MergeTask{{ID: "a"}}}, "a",
			MergeState{Tasks: []MergeTask{{ID: "a", Finished: true}}}, MergeEffects{Takes: true, Last: true, Closes: []string{}}},
		{"the sink of a chain closes each task it needs through another", MergeState{Tasks: []MergeTask{
			{ID: "a"}, {ID: "b", Needs: []string{"a"}, Finished: true}, {ID: "c", Needs: []string{"b"}}}}, "c",
			MergeState{Tasks: []MergeTask{{ID: "a"}, {ID: "b", Needs: []string{"a"}, Finished: true}, {ID: "c", Needs: []string{"b"}, Finished: true}}},
			MergeEffects{Takes: true, Closes: []string{"a", "b"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, effects := MergeStep(tc.state, TaskMerged{Task: tc.merged})
			if !reflect.DeepEqual(next, tc.next) || !reflect.DeepEqual(effects, tc.effects) {
				t.Fatalf("MergeStep(%s) = %+v, %+v\nwant %+v, %+v", tc.merged, next, effects, tc.next, tc.effects)
			}
		})
	}
}

// The issue's merge, which an issue-wide read takes, is the one unfinished task that merges, the
// last in id order of several, the last in id order once every one is finished, and none where no
// task merges. So the merge the issue's close waits for, the last unfinished one, is always the
// one named.
func TestTheIssuesMergeIsItsLastUnfinishedMerge(t *testing.T) {
	t.Parallel()
	two := func(aDone, bDone bool) MergeState {
		return MergeState{Tasks: []MergeTask{{ID: "a", Needs: []string{"c"}, Finished: aDone}, {ID: "b", Finished: bDone}, {ID: "c", Finished: true}}}
	}
	for _, tc := range []struct {
		name  string
		state MergeState
		want  string
		ok    bool
	}{
		{"both run", two(false, false), "b", true},
		{"b merged", two(false, true), "a", true},
		{"a merged", two(true, false), "b", true},
		{"both merged", two(true, true), "b", true},
		{"no task", MergeState{}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := tc.state.LastMerge(); got != tc.want || ok != tc.ok {
				t.Fatalf("LastMerge = %q, %t, want %q, %t", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestMergeStateKeepsNestedPartsOutOfImplicitSinks(t *testing.T) {
	t.Parallel()
	state := MergeState{Tasks: []MergeTask{
		{ID: "f"}, {ID: "f1", PartOf: "f"},
		{ID: "f2", PartOf: "f"}, {ID: "f21", PartOf: "f2"},
		{ID: "g"},
	}}
	if got := state.Merging(); !reflect.DeepEqual(got, []string{"f", "g"}) {
		t.Fatalf("implicit merging tasks = %v, want f and g", got)
	}
	state.Tasks[3].Merges = true
	if got := state.Merging(); !reflect.DeepEqual(got, []string{"f", "f21", "g"}) {
		t.Fatalf("explicit part merge = %v, want f, f21 and g", got)
	}
}
