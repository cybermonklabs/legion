package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// bOnMain is input b done and merged on its own: its work is on main.
func bOnMain() Task {
	b := aOnMain()
	b.ID, b.PassedHead, b.JoinedHead = "b", "b1", "b1"
	return b
}

// attestingAB is the fixture of head_failed_test.go (`integration a`) with f's tester run attesting
// a and b, as c's run attests its inputs in step_attest_test.go's attesting: f needs both, its join
// of attempt 1 holds their passed heads, and b is on main.
func attestingAB(a Task) State {
	return with(integration(a), func(s *State) {
		s.Tasks = []Task{s.Tasks[0], bOnMain(), s.Tasks[1], s.Tasks[2]}
		s.Tasks[2].Needs = []string{"a", "b"}
		s.Tasks[2].JoinedInputs = []Input{{Key: "a", Head: "a1"}, {Key: "b", Head: "b1"}}
	})
}

// fFailsA is f's tester's failure at f1 naming a, its ancestry read proving a1 and b1 joined.
func fFailsA() Report {
	return Report{Key: "f-fail", Claim: cTester, Role: Tester, Task: "f", Generation: 3, Serving: 3, Entry: 1, Commit: "f1",
		Verdict: VerdictFail, Summary: "tests fail", Body: failBody, Write: WriteWritten, Record: "rec-f", Version: 1, Session: "s-tester",
		FailedTasks: []string{"a"},
		Read:        AttestationRead{Task: "f", Position: 1, Entry: 1, Attempt: 1, Head: "f1", Inputs: []Input{{Key: "a", Head: "a1"}, {Key: "b", Head: "b1"}}}}
}

// fFailedRun is the end of f's tester run of entry 1, failed, returning nowhere.
var fFailedRun = StepRecord{Task: "f", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Result: ResultFailed, Record: "rec-f", Commit: "f1"}

// Report path 1a, row 6 of the Go cases of design row 1 of INFRA-3570 (the Lean copy's
// Rows/ReportPath.lean, report_path_rule, otherwise case; Faults/DefectReadsDone.lean refutes the
// isDone reading on this shape): a failed input done with no merge of its own goes back, counted
// where it was done; an input on main stays; no defect.
func TestReportPathReturnsAFailedDoneInputThatMergesOnlyThroughTheTask(t *testing.T) {
	t.Parallel()
	start := attestingAB(aThroughF())
	next, effects := Step(start, NewReport(200, fFailsA()))
	if defects := defectsOf(effects); len(defects) != 0 {
		t.Fatalf("record_defect = %+v: want none, since a merges only through f, so a return takes its work back", defects)
	}
	a := next.Tasks[0]
	if a.State != TaskRunning || a.At != 1 || a.Pass != 1 || a.Rounds != 1 || a.Wait != "" {
		t.Fatalf("a = %+v: want it running at 1, its last implementing place, Pass 1, Rounds 1 (counted where it was done)", a)
	}
	owed := owesOf(effects, EffectOweTask)
	wantFailed := FailedInput{Task: "f", Place: 1, Input: "a", Head: "a1"}
	wantReport := Handoff{Word: "test", Version: 1, Role: Tester, Session: "s-tester", Head: "f1", Verdict: VerdictFail, Summary: "tests fail", Body: failBody}
	if len(owed) != 1 || owed[0].Task != "a" || owed[0].Place != 1 || owed[0].Entry != 2 || !owed[0].MovedBack ||
		owed[0].Failed != wantFailed || owed[0].Report != wantReport {
		t.Fatalf("owe_task = %+v: want a's start alone, at 1, entry 2, moved back, for %+v, carrying %+v", owed, wantFailed, wantReport)
	}
	if !reflect.DeepEqual(next.Tasks[1], start.Tasks[1]) {
		t.Fatalf("b = %+v: want it unchanged, since its work is on main", next.Tasks[1])
	}
	if f := next.Tasks[2]; f.State != TaskRunning || f.At != 1 || f.Wait != WaitAttestation {
		t.Fatalf("f = %+v: want it at 1, waiting for attestation", f)
	}
	if !reflect.DeepEqual(next.Tasks[3], start.Tasks[3]) {
		t.Fatalf("d = %+v: want it unchanged", next.Tasks[3])
	}
	if ended := stepsOf(effects); len(ended) != 1 || ended[0] != fFailedRun {
		t.Fatalf("end_step = %+v: want f's tester run alone ended, %+v", ended, fFailedRun)
	}
}

// Report path 1a, row 7 of the Go cases of design row 1 of INFRA-3570 (the Lean copy's
// Rows/ReportPath.lean, report_path_rule, defect case, and defect_frame): where every failed input
// is on main, the failure records one defect with doneInputsDefectWords, owes no start, and f moves
// on as a pass would, its run ending failed, returning nowhere; every other task stays.
func TestReportPathRecordsTheDefectWhereEveryFailedInputIsOnMain(t *testing.T) {
	t.Parallel()
	start := attestingAB(aOnMain())
	next, effects := Step(start, NewReport(200, fFailsA()))
	want := Defect{Task: "f", Place: 1,
		Why: "step 1 (tester) of task f of LEG-7 failed a: tests fail. Each of them is done and merged on its own, so no return takes its work back."}
	defects := defectsOf(effects)
	if len(defects) != 1 || defects[0] != want {
		t.Fatalf("record_defect = %+v: want exactly one, %+v", defects, want)
	}
	if owed := owesOf(effects, EffectOweTask, EffectAwaitAgent); len(owed) != 0 {
		t.Fatalf("starts owed = %+v: want none", owed)
	}
	for _, i := range []int{0, 1, 3} {
		if !reflect.DeepEqual(next.Tasks[i], start.Tasks[i]) {
			t.Fatalf("task %s = %+v: want it unchanged", start.Tasks[i].ID, next.Tasks[i])
		}
	}
	if f := next.Tasks[2]; f.State != TaskPassed || f.At != 1 || f.Wait != "" || f.PassedHead != "f1" {
		t.Fatalf("f = %+v: want it passed at 1 with its head f1 and no wait, moved on past its last step", f)
	}
	if ended := stepsOf(effects); len(ended) != 1 || ended[0] != fFailedRun {
		t.Fatalf("end_step = %+v: want f's tester run alone ended, %+v", ended, fFailedRun)
	}
	isKind := func(kind EffectKind) func(Effect) bool { return func(e Effect) bool { return e.Kind == kind } }
	if slices.IndexFunc(effects, isKind(EffectRecordDefect)) > slices.IndexFunc(effects, isKind(EffectEndStep)) {
		t.Fatalf("effects = %v: want record_defect before the run's end_step", kindsOf(effects))
	}
}

// defectsOf is the Defect of each record_defect of effects.
func defectsOf(effects []Effect) []Defect {
	var found []Defect
	for _, e := range effectsOf(effects, EffectRecordDefect) {
		found = append(found, e.Defect)
	}
	return found
}

// owesOf is the Owe of each effect of effects whose kind is one of kinds.
func owesOf(effects []Effect, kinds ...EffectKind) []Owe {
	var found []Owe
	for _, e := range effects {
		if slices.Contains(kinds, e.Kind) {
			found = append(found, e.Owe)
		}
	}
	return found
}

// stepsOf is the StepRecord of each end_step of effects.
func stepsOf(effects []Effect) []StepRecord {
	var found []StepRecord
	for _, e := range effectsOf(effects, EffectEndStep) {
		found = append(found, e.Step)
	}
	return found
}
