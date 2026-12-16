package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// ciFailing is a head_failed of CI at head of task, at time at, naming the failing checks.
func ciFailing(at core.Time, task, head string, failing ...string) Event {
	return NewHeadFailed(at, HeadFailed{Task: task, Head: head, Kind: HeadFailedCI, Failing: failing})
}

// startsOf is the number of starts of effects: owe_task, await_agent and await_children.
func startsOf(effects []Effect) int {
	return len(owesOf(effects, EffectOweTask, EffectAwaitAgent, EffectAwaitChildren))
}

// The Lean copy's Faults/HeadFailedTwice.lean (LEGION, 00:01Z): a red settlement repeated at the
// head of the task's last return makes no second return. twice_returns_twice is the double return
// of the core before the rule: the second settlement withdrew the start, counted a second round and
// owed a second start.
func TestARepeatedRedSettlementMakesNoSecondReturn(t *testing.T) {
	t.Parallel()
	afterFirst, first := Step(hfImplementing(2), failedAt("a", "a1", HeadFailedCI))
	if a := afterFirst.Tasks[0]; a.Rounds != 1 || !reflect.DeepEqual(a.LastReturn, HeadReturn{Head: "a1"}) {
		t.Fatalf("a after the first settlement = %+v: want Rounds 1 and its last return at a1", a)
	}
	if len(afterFirst.Owed) != 1 || afterFirst.Owed[0].Task != "a" {
		t.Fatalf("owed after the first settlement = %+v: want a's start alone", afterFirst.Owed)
	}
	t.Run("twice_returns_twice: the same checks again change nothing", func(t *testing.T) {
		t.Parallel()
		next, effects := Step(afterFirst, NewHeadFailed(201, HeadFailed{Task: "a", Head: "a1", Kind: HeadFailedCI}))
		if len(effects) != 0 || !reflect.DeepEqual(next, afterFirst) {
			t.Fatalf("second settlement: effects %v, rounds %d: want (afterFirst, []), one owe_task over both, rounds 1",
				kindsOf(effects), next.Tasks[0].Rounds)
		}
		if n := len(effectsOf(append(slices.Clone(first), effects...), EffectOweTask)); n != 1 {
			t.Fatalf("owe_task over both settlements = %d, want 1", n)
		}
	})
	t.Run("new_check_joins_while_owed: a new check joins the last return, nothing emitted", func(t *testing.T) {
		t.Parallel()
		next, effects := Step(afterFirst, ciFailing(201, "a", "a1", "lint"))
		want := with(afterFirst, func(s *State) { s.Tasks[0].LastReturn = HeadReturn{Head: "a1", Failing: []string{"lint"}} })
		if len(effects) != 0 || !reflect.DeepEqual(next, want) {
			t.Fatalf("effects %v, a = %+v: want none and a's last return failing [lint]", kindsOf(effects), next.Tasks[0])
		}
	})
	t.Run("new_check_told_once_delivered: the delivered start's claim is told the new check once", func(t *testing.T) {
		t.Parallel()
		delivered := with(afterFirst, func(s *State) { s.Owed = nil })
		_, effects := Step(delivered, ciFailing(201, "a", "a1", "lint"))
		want := []Effect{{ID: delivered.LastEffect + 1, Kind: EffectTell, Tell: Tell{Claim: cImplementer, Role: Implementer, Task: "a",
			Why: "more checks fail at head a1 of task a of LEG-7: lint"}}}
		if !reflect.DeepEqual(effects, want) {
			t.Fatalf("effects = %+v\nwant %+v", effects, want)
		}
	})
}

// The Go cases of rule 2's note (LEGION, 00:01Z): two red settlements of head a1, the start of the
// first return delivered between them or not.
func TestARepeatedRedSettlementGrowsTheLastReturn(t *testing.T) {
	t.Parallel()
	afterFirst, first := Step(hfImplementing(2), ciFailing(200, "a", "a1", "lint"))
	if o := owesOf(first, EffectOweTask); len(o) != 1 || !strings.HasSuffix(o[0].Reason, "; failing: lint") {
		t.Fatalf("first settlement owes %+v: want one start whose reason ends with \"; failing: lint\"", o)
	}
	for _, c := range []struct {
		name      string
		delivered bool
		failing   []string
		want      []string
		tells     []string
	}{
		{name: "lint, then lint and unit, start not delivered", failing: []string{"lint", "unit"}, want: []string{"lint", "unit"}},
		{name: "lint twice changes nothing", failing: []string{"lint"}, want: []string{"lint"}},
		{name: "lint, then lint and unit, start delivered", delivered: true, failing: []string{"lint", "unit"},
			want: []string{"lint", "unit"}, tells: []string{"more checks fail at head a1 of task a of LEG-7: unit"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := afterFirst
			if c.delivered {
				start = with(afterFirst, func(s *State) { s.Owed = nil })
			}
			next, effects := Step(start, ciFailing(201, "a", "a1", c.failing...))
			a, was := next.Tasks[0], start.Tasks[0]
			if !slices.Equal(a.LastReturn.Failing, c.want) || a.LastReturn.Head != "a1" {
				t.Fatalf("last return = %+v, want a1 failing %v", a.LastReturn, c.want)
			}
			if a.Rounds != 1 || a.Reruns != was.Reruns || a.At != was.At || a.Pass != was.Pass {
				t.Fatalf("a = %+v: want Rounds 1 and its place, Pass and Reruns as before (%+v)", a, was)
			}
			if n := startsOf(effects); n != 0 {
				t.Fatalf("starts = %d, effects %v: want none", n, kindsOf(effects))
			}
			var told []string
			for _, e := range effects {
				if e.Kind != EffectTell || e.Tell.Claim != cImplementer || e.Tell.Role != Implementer || e.Tell.Task != "a" {
					t.Fatalf("effect %+v: want only tells to a's implementer", e)
				}
				told = append(told, e.Tell.Why)
			}
			if !slices.Equal(told, c.tells) {
				t.Fatalf("told %q, want %q", told, c.tells)
			}
			if len(c.failing) == 1 && !reflect.DeepEqual(next, start) {
				t.Fatalf("nothing new: the state changed")
			}
		})
	}
}

// A task that implements nothing waits passed for its returned inputs and keeps its last return: a
// repeat at its head tells each input that runs the new check once its start is delivered, and
// nothing before.
func TestARepeatedRedSettlementOfAnIntegrationTaskTellsItsInputs(t *testing.T) {
	t.Parallel()
	afterFirst, _ := Step(integration(aThroughF()), ciFailing(200, "f", "f1", "lint"))
	if f := afterFirst.Tasks[1]; f.State != TaskPassed || !reflect.DeepEqual(f.LastReturn, HeadReturn{Head: "f1", Failing: []string{"lint"}}) {
		t.Fatalf("f = %+v: want it passed, its last return f1 failing [lint]", f)
	}
	owed, effects := Step(afterFirst, ciFailing(201, "f", "f1", "lint", "unit"))
	if len(effects) != 0 || !slices.Equal(owed.Tasks[1].LastReturn.Failing, []string{"lint", "unit"}) {
		t.Fatalf("a's start owed: effects %v, f's last return %+v: want none and [lint unit]", kindsOf(effects), owed.Tasks[1].LastReturn)
	}
	delivered := with(afterFirst, func(s *State) { s.Owed = nil })
	_, effects = Step(delivered, ciFailing(201, "f", "f1", "lint", "unit"))
	want := []Effect{{ID: delivered.LastEffect + 1, Kind: EffectTell, Tell: Tell{Claim: cImplementer, Role: Implementer, Task: "a",
		Why: "more checks fail at head f1 of task f of LEG-7: unit"}}}
	if !reflect.DeepEqual(effects, want) {
		t.Fatalf("a's start delivered: effects = %+v\nwant %+v", effects, want)
	}
}

// head_failed carries the failing and cancelled checks (LEGION, 22:53Z): the one start the core owes
// names them, and so does the defect of a cancel.
func TestAFailedHeadNamesItsChecks(t *testing.T) {
	t.Parallel()
	checks := HeadFailed{Task: "a", Head: "a1", Kind: HeadFailedCI, Failing: []string{"lint", "unit"}, Cancelled: []string{"e2e"}}
	_, effects := Step(hfImplementing(2), NewHeadFailed(200, checks))
	if o := owesOf(effects, EffectOweTask); len(o) != 1 ||
		o[0].Reason != "a CI check failed at head a1 of task a of LEG-7; failing: lint, unit; cancelled: e2e" {
		t.Fatalf("owe_task = %+v: want one start naming the failing and cancelled checks", o)
	}
	merge := HeadFailed{Task: "f", Head: "f1", Kind: HeadFailedMerge, Failing: []string{"lint"}}
	_, effects = Step(integration(aOnMain()), NewHeadFailed(200, merge))
	want := "the merge of task f of LEG-7 failed at head f1; failing: lint" + hfOnMainEnd
	if d := defectsOf(effects); len(d) != 1 || d[0].Why != want {
		t.Fatalf("record_defect = %+v: want %q", d, want)
	}
}

// record_defect is idempotent on {Task, Place, Why} while the defect's next change has not started
// (OpenDefects; LEGION, 22:33Z), at each place the core records one.
func TestADefectIsRecordedOnce(t *testing.T) {
	t.Parallel()
	cancel := Defect{Task: "f", Place: 1, Why: hfCIWhy + hfOnMainEnd}
	t.Run("a cancel records its defect and opens it", func(t *testing.T) {
		t.Parallel()
		next, effects := Step(integration(aOnMain()), failedAt("f", "f1", HeadFailedCI))
		if d := defectsOf(effects); len(d) != 1 || !slices.Equal(next.OpenDefects, []Defect{cancel}) {
			t.Fatalf("record_defect %+v, open defects %+v: want one, and it open", d, next.OpenDefects)
		}
	})
	t.Run("a cancel whose defect is open records nothing new and still cancels", func(t *testing.T) {
		t.Parallel()
		start := with(integration(aOnMain()), func(s *State) { s.OpenDefects = []Defect{cancel} })
		next, effects := Step(start, failedAt("f", "f1", HeadFailedCI))
		if got, want := kindsOf(effects), []EffectKind{EffectMoot, EffectCancelTask, EffectEndStep}; !slices.Equal(got, want) {
			t.Fatalf("effects = %v, want %v", got, want)
		}
		if e := effectsOf(effects, EffectCancelTask); e[0].Defect != cancel || !slices.Equal(next.OpenDefects, []Defect{cancel}) {
			t.Fatalf("cancel_task %+v, open defects %+v: want the same defect, still open once", e[0].Defect, next.OpenDefects)
		}
	})
	t.Run("a report whose defect is open records nothing new and moves on as before", func(t *testing.T) {
		t.Parallel()
		open := Defect{Task: "f", Place: 1,
			Why: "step 1 (tester) of task f of LEG-7 failed a: tests fail. Each of them is done and merged on its own, so no return takes its work back."}
		start := with(attestingAB(aOnMain()), func(s *State) { s.OpenDefects = []Defect{open} })
		next, effects := Step(start, NewReport(200, fFailsA()))
		if d := defectsOf(effects); len(d) != 0 || !slices.Equal(next.OpenDefects, []Defect{open}) {
			t.Fatalf("record_defect %+v, open defects %+v: want none and the defect open once", d, next.OpenDefects)
		}
		if f := next.Tasks[2]; f.State != TaskPassed || f.At != 1 || f.Wait != "" {
			t.Fatalf("f = %+v: want it moved on, passed at 1", f)
		}
		if ended := stepsOf(effects); len(ended) != 1 || ended[0] != fFailedRun {
			t.Fatalf("end_step = %+v: want f's tester run ended failed", ended)
		}
	})
}

// gateIssue is the fixture of the copy's Rows/ReportPath.lean (Gate): a is on main, x passed with its
// read due, f tests a and x before its merge, and d, which needs f, runs its implementer.
func gateIssue() State {
	merger := LineStep{Phase: Merging, Role: Merger, Claim: cMerger}
	return State{Issue: issueKey, Tree: issueKey, Generation: 3, Owner: hfOwner, Attests: true,
		Tasks: []Task{aOnMain(),
			{ID: "x", Line: []LineStep{hfImplementer()}, At: 1, State: TaskPassed, PassedHead: "x1"},
			{ID: "f", Line: []LineStep{hfTester(), merger}, At: 1, State: TaskRunning, Needs: []string{"a", "x"},
				PullState: PullRequestOpen, PullHead: "f1", JoinedHead: "f1",
				JoinedInputs: []Input{{Key: "a", Head: "a1"}, {Key: "x", Head: "x1"}}, JoinAttempt: 1},
			{ID: "d", Line: []LineStep{hfImplementer()}, At: 1, State: TaskRunning, Needs: []string{"f"}}},
		Runs: []Run{hfRun("a", 1, Implementer, cImplementer, 1), hfRun("x", 1, Implementer, cImplementer, 1),
			hfRun("f", 1, Tester, cTester, 1), hfRun("d", 1, Implementer, cImplementer, 1)}}
}

// The reachable sequence of the copy's Faults/DefectRecordedTwice.lean (copy_records_once): f's tester
// fails a, on main, and the defect is recorded and opened; the step's settle joins f again, and a
// Settle leaves it so; the runner joins f and gives its tester entry 2, which fails a again with the
// same {Task, Place, Why}: exactly one record_defect in total. Without the open defect the same
// failure records it, so the open defect is why.
func TestADefectRecordedThenFailedAgainAfterARejoinIsRecordedOnce(t *testing.T) {
	t.Parallel()
	failsA := Report{Key: "f-fail", Claim: cTester, Role: Tester, Task: "f", Generation: 3, Serving: 3, Entry: 1, Commit: "f1",
		Verdict: VerdictFail, Summary: "a breaks", FailedTasks: []string{"a"}, Body: "{}"}
	theDefect := Defect{Task: "f", Place: 1,
		Why: "step 1 (tester) of task f of LEG-7 failed a: a breaks. Each of them is done and merged on its own, so no return takes its work back."}
	r1, e1 := Step(gateIssue(), NewReport(200, failsA))
	if got, want := kindsOf(e1), []EffectKind{EffectRecordDefect, EffectTell, EffectReadInputs, EffectEndStep, EffectJoin}; !slices.Equal(got, want) {
		t.Fatalf("first failure: effects %v, want %v", got, want)
	}
	if f := r1.Tasks[2]; !slices.Equal(r1.OpenDefects, []Defect{theDefect}) || f.Wait != WaitJoin || f.JoinAttempt != 2 {
		t.Fatalf("first failure: open defects %+v, f %+v: want the defect open and f joined again at attempt 2", r1.OpenDefects, f)
	}
	r2, e2 := Step(r1, NewSettle(300))
	if !reflect.DeepEqual(r2.Tasks[2], r1.Tasks[2]) || len(defectsOf(e2)) != 0 {
		t.Fatalf("settle: f %+v, defects %+v: want f as it was and no defect", r2.Tasks[2], defectsOf(e2))
	}
	joined := with(r2, func(s *State) {
		s.Tasks[2].Wait, s.Tasks[2].JoinedHead = "", "f2"
		s.Runs = putRun(s.Runs, hfRun("f", 1, Tester, cTester, 2))
	})
	failsA2 := failsA
	failsA2.Key, failsA2.Entry, failsA2.Commit = "f-fail-2", 2, "f2"
	r3, e3 := Step(joined, NewReport(400, failsA2))
	if d := defectsOf(e3); len(d) != 0 || !slices.Equal(r3.OpenDefects, []Defect{theDefect}) {
		t.Fatalf("second failure: record_defect %+v, open defects %+v: want none and the defect open once", d, r3.OpenDefects)
	}
	_, control := Step(with(joined, func(s *State) { s.OpenDefects = nil }), NewReport(400, failsA2))
	if d := defectsOf(control); len(d) != 1 || d[0] != theDefect {
		t.Fatalf("control, no open defect: record_defect %+v, want the defect recorded", d)
	}
}

// head_failed ends every open run of its task (LEGION, 22:33Z), of any entry and generation, from
// OpenRuns: an uncounted run (entry 0) the task's entry runs do not hold included.
func TestAFailedHeadEndsEveryOpenRunOfItsTask(t *testing.T) {
	t.Parallel()
	t.Run("an uncounted run of entry 0", func(t *testing.T) {
		t.Parallel()
		start := with(hfImplementing(2), func(s *State) {
			s.Runs = s.Runs[:1]
			s.OpenRuns = []OpenRun{{Generation: 3, Task: "a", Place: 2, Role: Tester, Claim: cTester}}
		})
		next, effects := Step(start, failedAt("a", "a1", HeadFailedCI))
		want := []StepRecord{{Task: "a", Place: 2, Role: Tester, Claim: cTester, Result: ResultFailed, ReturnedTo: 1, Generation: 3}}
		if got := stepsOf(effects); !slices.Equal(got, want) || len(next.OpenRuns) != 0 {
			t.Fatalf("end_step = %+v, open runs %+v: want %+v and none left", got, next.OpenRuns, want)
		}
	})
	t.Run("two open runs, one of an older generation, beside another task's", func(t *testing.T) {
		t.Parallel()
		other := OpenRun{Generation: 3, Task: "b", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 4}
		start := with(hfImplementing(2), func(s *State) {
			s.OpenRuns = []OpenRun{
				{Generation: 2, Task: "a", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1},
				other,
				{Generation: 3, Task: "a", Place: 2, Role: Tester, Claim: cTester, Entry: 1},
			}
		})
		next, effects := Step(start, failedAt("a", "a1", HeadFailedCI))
		want := []StepRecord{
			{Task: "a", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Result: ResultFailed, Generation: 2},
			{Task: "a", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Result: ResultFailed, ReturnedTo: 1, Generation: 3},
		}
		if got := stepsOf(effects); !slices.Equal(got, want) || !slices.Equal(next.OpenRuns, []OpenRun{other}) {
			t.Fatalf("end_step = %+v, open runs %+v: want %+v and b's run kept", got, next.OpenRuns, want)
		}
		if last := effects[len(effects)-1]; last.Kind != EffectEndStep {
			t.Fatalf("effects = %v: want the end_steps last", kindsOf(effects))
		}
	})
}
