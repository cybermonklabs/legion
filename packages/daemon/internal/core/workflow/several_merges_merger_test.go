package workflow

import (
	"slices"
	"testing"
)

// twoMergerCompletionsOwed is a plan of two tasks that merge by themselves, a and b, both past
// their merges: a's merge, the first, ended a (done), and b's, the last, left b verifying. The
// merger's completion of each merge is owed (MergerOwed holds both ids), each on a run of the
// merger given its task, entry 1 for a and 2 for b.
func twoMergerCompletionsOwed() State {
	line := func(impl string) []LineStep {
		return []LineStep{{Phase: Implementing, Role: Implementer, Claim: impl, Implements: true}, {Phase: Merging, Role: Merger, Claim: cMerger}}
	}
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, MergerOwed: []string{"a", "b"},
		Tasks: []Task{
			{ID: "a", Line: line(cImplA), At: 2, State: TaskDone},
			{ID: "b", Line: line(cImplB), At: 2, State: TaskVerifying},
		},
		Runs: []Run{
			{Task: "a", Place: 2, Role: Merger, Claim: cMerger, Entry: 1, Given: true},
			{Task: "b", Place: 2, Role: Merger, Claim: cMerger, Entry: 2, Given: true},
		},
		LastEffect: 10,
	}
}

// mergerCompletes is the merger's completion of the merge of task on its run of entry, at commit.
func mergerCompletes(task string, entry int64, commit string) Event {
	return NewReport(100, Report{Key: "k" + task, Claim: cMerger, Role: Merger, Task: task, Generation: 3, Serving: 3,
		Entry: entry, Commit: commit, Write: WriteWritten, Record: "rec", Version: 1, Session: "s"})
}

// Each merge of a plan of several merges has its merger's completion of its own (R12, R22; CHECK's
// witness each_merger_completion_its_own): the completion of a's merge is taken although a is done,
// it clears a's alone and asks the close to be judged; then the completion of b's merge clears b's
// and asks it again.
//
// The fault is the one mark of the release before, owed for the issue: the completion of a's merge
// is refused, a standing done, and the one mark is all or nothing.
func TestEachMergeHasItsOwnMergerCompletion(t *testing.T) {
	t.Parallel()
	judges := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectJudgeClose })
	}
	aDone, effects := Step(twoMergerCompletionsOwed(), mergerCompletes("a", 1, "ma"))
	if !slices.Equal(aDone.MergerOwed, []string{"b"}) || !judges(effects) {
		t.Fatalf("after the completion of a's merge MergerOwed = %q, judge_close %v; want [b] and the close judged; effects = %+v",
			aDone.MergerOwed, judges(effects), effects)
	}
	bDone, effects := Step(aDone, mergerCompletes("b", 2, "mb"))
	if len(bDone.MergerOwed) != 0 || !judges(effects) {
		t.Fatalf("after the completion of b's merge MergerOwed = %q, judge_close %v; want none and the close judged; effects = %+v",
			bDone.MergerOwed, judges(effects), effects)
	}
}
