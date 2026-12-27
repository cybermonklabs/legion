package workflow

import (
	"slices"
	"strings"
	"testing"
)

func umMerging(id string, needs ...string) Task {
	return Task{ID: id, Line: []LineStep{msImplStep("i" + id), msTestStep, msMergeStep}, At: 3, State: TaskRunning, Needs: needs,
		PassedHead: id + "1", JoinedHead: id + "1", UnchangedWork: true}
}

func umInput(id string, needs ...string) Task {
	return Task{ID: id, Line: []LineStep{msImplStep("i" + id)}, At: 1, State: TaskDone, Needs: needs, PassedHead: id + "1",
		JoinedHead: id + "1", UnchangedWork: true}
}

func umState(tasks ...Task) State {
	s := msBase()
	s.Attests = false
	s.Tasks = tasks
	s.Runs = []Run{{Task: "m", Place: 3, Role: Merger, Claim: "merger", Entry: 1, Given: true}}
	s.Owed = []Owed{{Effect: 9, Claim: "merger", Task: "m", Place: 3, Role: Merger, Entry: 1}}
	return s
}

func umTask(s State, id string) Task {
	t, _ := taskOf(s.Tasks, id)
	return t
}

func TestAPlannedMergeFinishesWithoutItsMergeOnlyWhenItsWholeHistoryChangedNothingAndNothingIsOwed(t *testing.T) {
	t.Parallel()
	changed := umMerging("m")
	changed.UnchangedWork = false
	outstanding := umMerging("m")
	outstanding.WorkOutstanding = true
	owedInput := umInput("a")
	owedInput.UnchangedWork = false
	mergedInput := umInput("a")
	mergedInput.UnchangedWork, mergedInput.PullState, mergedInput.PullHead = false, PullRequestMerged, "a1"
	carriedInput := umInput("a")
	carriedInput.UnchangedWork, carriedInput.PassedHeadOnMain = false, true
	for _, c := range []struct {
		name     string
		s        State
		finishes bool
	}{
		{name: "every run unchanged and nothing owed", s: umState(umMerging("m")), finishes: true},
		{name: "a run that changed its tree or has no observed start", s: umState(changed)},
		{name: "a pull request of its runs not merged", s: umState(outstanding)},
		{name: "a needed task whose work is owed", s: umState(umMerging("m", "a"), owedInput)},
		{name: "a needed task delivered by its own merge", s: umState(umMerging("m", "a"), mergedInput), finishes: true},
		{name: "a needed task whose passed head is on main", s: umState(umMerging("m", "a"), carriedInput), finishes: true},
		{name: "a needed task whose own history changed nothing", s: umState(umMerging("m", "a"), umInput("a")), finishes: true},
		{name: "two needed tasks that share one unchanged input", s: umState(umMerging("m", "b", "c"), umInput("b", "a"), umInput("c", "a"), umInput("a")),
			finishes: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.s, NewSettle(500))
			m := umTask(got, "m")
			if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectTakeMerge }) {
				t.Fatalf("the settle took a merge: %+v", effects)
			}
			if !c.finishes {
				if m.State != TaskRunning || m.At != 3 || !slices.ContainsFunc(got.Owed, func(o Owed) bool { return o.Task == "m" && o.Role == Merger }) {
					t.Fatalf("task m is %s at %d with owed %+v, want it running at its merge with the merger still owed", m.State, m.At, got.Owed)
				}
				return
			}
			if m.State != TaskDone || slices.ContainsFunc(got.Owed, func(o Owed) bool { return o.Task == "m" }) {
				t.Fatalf("task m is %s with owed %+v, want it done with nothing owed", m.State, got.Owed)
			}
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectNotice && e.Notice.Task == "m" && strings.Contains(e.Notice.Summary, "needs no merge")
			}) {
				t.Fatalf("the settle told no one that task m needs no merge: %+v", effects)
			}
			again, more := Step(got, NewSettle(600))
			if umTask(again, "m").State != TaskDone || slices.ContainsFunc(more, func(e Effect) bool { return e.Kind == EffectNotice }) {
				t.Fatalf("a second settle answered %+v, want task m done and no second notice", more)
			}
		})
	}
}

func TestAnUnchangedMergersReportNeverDischargesItsMerge(t *testing.T) {
	t.Parallel()
	m := umMerging("m")
	m.UnchangedWork = false
	s := umState(m)
	s.Runs[0].StartCommit = "m1"
	got, effects := Step(s, NewReport(500, Report{Key: "merge-1", Claim: "merger", Role: Merger, Task: "m", Generation: 3, Serving: 3, Entry: 1,
		Commit: "m1", Summary: "nothing to merge", Record: "rec-merge", Version: 1, Session: "s-merge"}))
	if task := umTask(got, "m"); task.State != TaskRunning || task.At != 3 ||
		slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectTakeMerge || e.Kind == EffectNotice }) {
		t.Fatalf("the merger's report at its run's start left task m %s at %d with effects %+v, want it running at its merge", task.State, task.At, effects)
	}
}

func TestAnUnchangedTaskEnteringItsMergeFinishesWithoutStartingAMerger(t *testing.T) {
	t.Parallel()
	m := umMerging("m")
	m.At = 2
	s := umState(m)
	s.Runs = []Run{{Task: "m", Place: 2, Role: Tester, Claim: "t", Entry: 1, Given: true}}
	s.Owed = nil
	got, effects := Step(s, NewReport(500, Report{Key: "test-1", Claim: "t", Role: Tester, Task: "m", Generation: 3, Serving: 3, Entry: 1,
		Commit: "m1", Verdict: VerdictPass, Summary: "tests pass", Body: `{"test":1}`, Record: "rec-test", Version: 1, Session: "s-test"}))
	if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOweTask && e.Owe.Role == Merger }) {
		t.Fatalf("the tester's pass owed task m's merger: %+v", effects)
	}
	if task := umTask(got, "m"); task.State != TaskDone || task.At != 3 ||
		!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectFinishUnchanged && e.Step.Task == "m" && e.Step.Place == 3 }) {
		t.Fatalf("after the tester's pass task m is %s at %d with effects %+v, want it done at its merge by one unchanged finish", task.State, task.At, effects)
	}
}
