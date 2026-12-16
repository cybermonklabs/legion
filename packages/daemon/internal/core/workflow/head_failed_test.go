package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The fixture of the Lean copy's Faults/HeadFailedIgnored.lean: issue LEG-7, generation 3, owned by
// LEG-7/architect. Task f tests a and implements nothing; its own pull request stands at f1. Task d
// needs f and waits for it at place 0. f's tester runs entry 1, with its run open and its task owed
// by effect 1.
const (
	hfOwner     = "LEG-7/architect"
	hfMoot      = "LEG-7/f/1/tester/1"
	hfCIWhy     = "a CI check failed at head f1 of task f of LEG-7"
	hfMergeWhy  = "the merge of task f of LEG-7 failed at head f1"
	hfOnMainEnd = ", and the work of each task it reads is on main, so no return takes it back."
)

func hfImplementer() LineStep {
	return LineStep{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true, Type: TypeImplementation}
}

func hfTester() LineStep {
	return LineStep{Phase: Testing, Role: Tester, Claim: cTester, Attests: true, Type: TypeTesting}
}

func hfRun(task string, place int64, role, claim string, entry int64) Run {
	return Run{Task: task, Place: place, Role: role, Claim: claim, Entry: entry, Given: true}
}

// aOnMain is input a done and merged on its own: its work is on main.
func aOnMain() Task {
	return Task{ID: "a", Line: []LineStep{hfImplementer(), {Phase: Merging, Role: Merger, Claim: cMerger}}, At: 2,
		State: TaskDone, PassedHead: "a1", JoinedHead: "a1"}
}

// aThroughF is input a done with no merge of its own: its work reaches main only through f.
func aThroughF() Task {
	return Task{ID: "a", Line: []LineStep{hfImplementer()}, At: 1, State: TaskDone, PassedHead: "a1", JoinedHead: "a1"}
}

// integration is the copy's `integration a`: a, the integration task f at its tester, and d, which
// needs f.
func integration(a Task) State {
	return State{Issue: issueKey, Tree: issueKey, Generation: 3, Owner: hfOwner, Attests: true,
		Tasks: []Task{a,
			{ID: "f", Line: []LineStep{hfTester()}, At: 1, State: TaskRunning, Needs: []string{"a"},
				PullState: PullRequestOpen, PullHead: "f1", JoinedHead: "f1", JoinedInputs: []Input{{Key: "a", Head: "a1"}}, JoinAttempt: 1},
			{ID: "d", Line: []LineStep{hfImplementer()}, State: TaskRunning, Needs: []string{"f"}}},
		Runs:       []Run{hfRun("a", 1, Implementer, cImplementer, 1), hfRun("f", 1, Tester, cTester, 1)},
		OpenRuns:   []OpenRun{{Generation: 3, Task: "f", Place: 1, Role: Tester, Claim: cTester, Entry: 1}},
		Owed:       []Owed{{Effect: 1, Claim: cTester, Task: "f", Place: 1, Role: Tester, Entry: 1}},
		LastEffect: 1}
}

// hfImplementing is the copy's `implementing`: task a implements and stands at place, its pull
// request's head a1.
func hfImplementing(place int64) State {
	runs := []Run{hfRun("a", 1, Implementer, cImplementer, 1)}
	if place == 2 {
		runs = append(runs, hfRun("a", 2, Tester, cTester, 1))
	}
	return State{Issue: issueKey, Tree: issueKey, Generation: 3, Owner: hfOwner,
		Tasks: []Task{{ID: "a", Line: []LineStep{hfImplementer(), hfTester()}, At: place, State: TaskRunning,
			PullState: PullRequestOpen, PullHead: "a1", PassedHead: "a1"}},
		Runs: runs}
}

// withOpenRun is s with task a's run of role at place, entry 1, open in OpenRuns (the generation
// 3 run a start opened).
func withOpenRun(s State, place int64, role, claim string) State {
	return with(s, func(s *State) {
		s.OpenRuns = []OpenRun{{Generation: 3, Task: "a", Place: place, Role: role, Claim: claim, Entry: 1}}
	})
}

func failedAt(task, head, kind string) Event {
	return NewHeadFailed(200, HeadFailed{Task: task, Head: head, Kind: kind})
}

func effectsOf(effects []Effect, kind EffectKind) []Effect {
	var found []Effect
	for _, e := range effects {
		if e.Kind == kind {
			found = append(found, e)
		}
	}
	return found
}

// The three shapes of design row 1 of INFRA-3570 and its stale head, as the Lean copy states them
// (Rows/HeadFailed.lean, head_failed_rule; the examples of Faults/HeadFailedIgnored.lean).
func TestAFailedHeadLeavesNoTaskUnableToMove(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, kind, why string
	}{
		{name: "ci", kind: HeadFailedCI, why: hfCIWhy},
		{name: "merge", kind: HeadFailedMerge, why: hfMergeWhy},
	} {
		t.Run("every input on main records one defect and cancels the task, "+c.name, func(t *testing.T) {
			t.Parallel()
			start := integration(aOnMain())
			next, effects := Step(start, failedAt("f", "f1", c.kind))
			defect := Defect{Task: "f", Place: 1, Why: c.why + hfOnMainEnd}
			want := []Effect{
				{ID: 2, Kind: EffectMoot, Moot: core.Moot{Kind: ObligationStep, Subject: hfMoot, Episode: 1, By: core.EntrySuperseded}},
				{ID: 3, Kind: EffectRecordDefect, Defect: defect},
				{ID: 4, Kind: EffectCancelTask, Defect: defect},
				{ID: 5, Kind: EffectEndStep, Step: StepRecord{Task: "f", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultFailed, Generation: 3}},
			}
			if !reflect.DeepEqual(effects, want) {
				t.Fatalf("effects = %+v\nwant %+v", effects, want)
			}
			f := next.Tasks[1]
			if f.State != TaskCancelled || f.PassedHead != "" || f.JoinedHead != "" || len(f.JoinedInputs) != 0 || f.Wait != "" {
				t.Fatalf("f = %+v, want it cancelled with its heads and join cleared", f)
			}
			if !reflect.DeepEqual(next.Tasks[0], start.Tasks[0]) || !reflect.DeepEqual(next.Tasks[2], start.Tasks[2]) || len(next.Owed) != 0 {
				t.Fatalf("tasks = %+v, owed %+v: want a and d unchanged and f's owed start withdrawn", next.Tasks, next.Owed)
			}
		})
		t.Run("an input that merges only through the task returns, counted, "+c.name, func(t *testing.T) {
			t.Parallel()
			start := integration(aThroughF())
			next, effects := Step(start, failedAt("f", "f1", c.kind))
			if n := len(effectsOf(effects, EffectRecordDefect)) + len(effectsOf(effects, EffectCancelTask)); n != 0 {
				t.Fatalf("effects = %+v: want no defect and no cancel", effects)
			}
			a := next.Tasks[0]
			if a.State != TaskRunning || a.At != 1 || a.Pass != 1 || a.Rounds != 1 || a.Wait != "" {
				t.Fatalf("a = %+v: want it running at 1, Pass 1, Rounds 1", a)
			}
			owed := effectsOf(effects, EffectOweTask)
			wantFailed := FailedInput{Task: "f", Place: 1, Input: "a", Head: "a1"}
			if len(owed) != 1 || owed[0].Owe.Task != "a" || owed[0].Owe.Place != 1 || owed[0].Owe.Entry != 2 || !owed[0].Owe.MovedBack ||
				owed[0].Owe.Failed != wantFailed || owed[0].Owe.Reason != c.why {
				t.Fatalf("owed = %+v: want a's start at 1, entry 2, moved back, for %+v, with %q", owed, wantFailed, c.why)
			}
			f := next.Tasks[1]
			if f.State != TaskPassed || f.Wait != "" || f.JoinedHead != "" || len(f.JoinedInputs) != 0 || f.At != 1 {
				t.Fatalf("f = %+v: want it passed at 1 with no wait and its join cleared", f)
			}
			last := effects[len(effects)-1]
			if last.Kind != EffectEndStep || last.Step != (StepRecord{Task: "f", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultFailed, Generation: 3}) {
				t.Fatalf("last effect = %+v: want f's tester run of entry 1 ended failed, returning nowhere", last)
			}
			if !reflect.DeepEqual(next.Tasks[2], start.Tasks[2]) {
				t.Fatalf("d = %+v: want it unchanged", next.Tasks[2])
			}
		})
	}
	t.Run("a task that implements returns to its first implementation step, counted", func(t *testing.T) {
		t.Parallel()
		next, effects := Step(withOpenRun(hfImplementing(2), 2, Tester, cTester), failedAt("a", "a1", HeadFailedCI))
		a := next.Tasks[0]
		if a.At != 1 || a.State != TaskRunning || a.Rounds != 1 || a.Pass != 1 || a.PassedHead != "" || a.Wait != "" {
			t.Fatalf("a = %+v: want it running at 1, Rounds 1, Pass 1, its passed head cleared", a)
		}
		want := []EffectKind{EffectOweTask, EffectOpen, EffectEndStep}
		if got := kindsOf(effects); !slices.Equal(got, want) {
			t.Fatalf("effects = %v, want %v", got, want)
		}
		if o := effects[0].Owe; o.Task != "a" || o.Place != 1 || o.Entry != 2 || !o.MovedBack || o.Reason != "a CI check failed at head a1 of task a of LEG-7" {
			t.Fatalf("owe = %+v: want a's implementer owed at 1, entry 2, moved back, with the CI words", o)
		}
		if s := effects[2].Step; s != (StepRecord{Task: "a", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Result: ResultFailed, ReturnedTo: 1, Generation: 3}) {
			t.Fatalf("end_step = %+v: want a's tester run ended failed, returning to 1", s)
		}
	})
	t.Run("a task at its only implementation step ends the run it had and owes a new entry", func(t *testing.T) {
		t.Parallel()
		next, effects := Step(withOpenRun(hfImplementing(1), 1, Implementer, cImplementer), failedAt("a", "a1", HeadFailedCI))
		if a := next.Tasks[0]; a.At != 1 || a.Rounds != 1 || a.Pass != 1 {
			t.Fatalf("a = %+v: want it at 1 again, Rounds 1, Pass 1", a)
		}
		owed := effectsOf(effects, EffectOweTask)
		if len(owed) != 1 || owed[0].Owe.Entry != 2 || owed[0].Owe.Place != 1 {
			t.Fatalf("owed = %+v: want the implementer owed entry 2 at 1", owed)
		}
		ended := effectsOf(effects, EffectEndStep)
		want := StepRecord{Task: "a", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Result: ResultFailed, ReturnedTo: 1, Generation: 3}
		if len(ended) != 1 || ended[0].Step != want {
			t.Fatalf("end_step = %+v: want the run of entry 1 ended, %+v", ended, want)
		}
	})
	for _, c := range []struct {
		name  string
		start State
		event Event
	}{
		{name: "a head that is not the task's own pull request's head", start: integration(aOnMain()), event: failedAt("f", "f0", HeadFailedCI)},
		{name: "an empty head", start: with(integration(aOnMain()), func(s *State) { s.Tasks[1].PullHead = "" }), event: failedAt("f", "", HeadFailedCI)},
		{name: "a task the state does not hold", start: integration(aOnMain()), event: failedAt("x", "f1", HeadFailedCI)},
		{name: "a tree that lingers", start: with(integration(aOnMain()), func(s *State) { s.Lingers = true }), event: failedAt("f", "f1", HeadFailedCI)},
		{name: "a task already done", start: with(integration(aOnMain()), func(s *State) { s.Tasks[1].State = TaskDone }), event: failedAt("f", "f1", HeadFailedMerge)},
		{name: "a task at no step of its line", start: with(integration(aOnMain()), func(s *State) { s.Tasks[1].At = 0 }), event: failedAt("f", "f1", HeadFailedCI)},
	} {
		t.Run("stale: "+c.name+" changes nothing", func(t *testing.T) {
			t.Parallel()
			next, effects := Step(c.start, c.event)
			if len(effects) != 0 || !reflect.DeepEqual(next, c.start) {
				t.Fatalf("effects = %+v, state changed %v: want (s, [])", effects, !reflect.DeepEqual(next, c.start))
			}
		})
	}
}

func kindsOf(effects []Effect) []EffectKind {
	var out []EffectKind
	for _, e := range effects {
		out = append(out, e.Kind)
	}
	return out
}
