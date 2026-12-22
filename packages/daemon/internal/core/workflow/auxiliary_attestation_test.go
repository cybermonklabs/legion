package workflow

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func auxiliaryGateState() State {
	gate := func(id, input string) Task {
		return Task{ID: id, Line: ownHeadMergeLine(), At: 1, State: TaskRunning, Needs: []string{input}, Wait: WaitAttestation,
			PassedHead: "h" + id, JoinedHead: "h" + id, PullState: PullRequestOpen, PullHead: "h" + id,
			JoinedInputs: []Input{{Key: input, Head: "h" + input}, {Key: "head:" + id, Head: "h" + id}},
			ReadCompared: []Input{{Key: input, Head: "h" + input}}, ReadComparedKnown: true}
	}
	a := doneInput("a", cImplB, "ha")
	a.State = TaskPassed
	a.PassedHeadOnMain = true
	return State{Issue: "LEG-7", Tree: "LEG-7", Generation: 3, Attests: true, Tasks: []Task{
		a, doneInput("b", cImplD, "hb"), {ID: "c", Line: implementing("impl-c"), State: TaskRunning},
		gate("m", "a"), gate("n", "b"),
		{ID: "t", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
			{Phase: Reviewing, Role: Reviewer, Claim: cReviewer, Attests: true}}, At: 2, State: TaskDone,
			Needs: []string{"a", "b", "c"}, AttestationTargets: []string{"a", "b", "c"},
			PassedHead: "ht", PassedHeadOnMain: true, JoinedHead: "ht", Pass: 3, JoinAttempt: 2},
	}, Runs: []Run{
		{Task: "m", Place: 1, Role: Implementer, Claim: "impl-m", Entry: 1, Given: true},
		{Task: "n", Place: 1, Role: Implementer, Claim: "impl-n", Entry: 2, Given: true},
		{Task: "t", Place: 1, Role: Tester, Claim: cTester, Entry: 7, Given: true},
		{Task: "t", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 3, Given: true},
	}, Rows: []Row{
		{Task: "m", Place: 1, Role: Implementer, Commit: "hm", Completed: 10},
		{Task: "n", Place: 1, Role: Implementer, Commit: "hn", Completed: 10},
		{Task: "t", Place: 1, Role: Tester, Commit: "ht", Completed: 11, Verdict: VerdictPass},
		{Task: "t", Place: 2, Role: Reviewer, Commit: "ht", Completed: 12, Verdict: VerdictPass},
	}}
}

func auxiliaryOwes(effects []Effect, task string) []Owe {
	var owes []Owe
	for _, f := range effects {
		if f.Kind == EffectOweTask && f.Owe.Task == task {
			owes = append(owes, f.Owe)
		}
	}
	return owes
}

// Both gates contribute inputs to the same two ordinals; neither gate reads C.
func TestAnExtraRunOfAStepAtANewHeadLeavesTheTaskWhereItStands(t *testing.T) {
	t.Parallel()
	s := auxiliaryGateState()
	next, effects := Step(s, NewSettle(200))
	owes := auxiliaryOwes(effects, "t")
	if len(owes) != 2 || owes[0].Place != 1 || owes[0].Role != Tester || owes[0].Claim != cTester || owes[0].Entry != 8 ||
		owes[1].Place != 2 || owes[1].Role != Reviewer || owes[1].Claim != cReviewer || owes[1].Entry != 4 {
		t.Fatalf("want two fresh starts of the attesting ordinals, got %+v; effects %v", owes, kindsOf(effects))
	}
	for _, o := range owes {
		wire, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			AuxiliaryRead struct {
				Head   string
				Inputs []Input
			}
		}
		if err := json.Unmarshal(wire, &got); err != nil {
			t.Fatal(err)
		}
		want := []Input{{Key: "a", Head: "ha"}, {Key: "b", Head: "hb"}}
		if o.MovedBack || got.AuxiliaryRead.Head != "ht" || !slices.Equal(got.AuxiliaryRead.Inputs, want) {
			t.Fatalf("extra start %d must read ht with exactly %v without moving back: %s", o.Place, want, wire)
		}
	}
	if !reflect.DeepEqual(s.Tasks, next.Tasks) || !reflect.DeepEqual(s.Rows, next.Rows) {
		t.Fatalf("the repair moved a task or replaced a report: before=%+v after=%+v", s.Tasks, next.Tasks)
	}
	_, again := Step(next, NewSettle(201))
	if owes := auxiliaryOwes(again, "t"); len(owes) != 0 {
		t.Fatalf("repeated settle duplicated the starts: %+v", owes)
	}
}

func TestALateAuxiliaryFailureIsMootedBeforeItCanReturnAnInput(t *testing.T) {
	t.Parallel()
	s, effects := Step(auxiliaryGateState(), NewSettle(200))
	owes := auxiliaryOwes(effects, "t")
	if len(owes) != 2 {
		t.Fatalf("need the original exact entries: effects %v", kindsOf(effects))
	}
	i, _ := taskIndex(s.Tasks, "b")
	b := s.Tasks[i]
	b.PassedHead = "hb2"
	s.Tasks = putTask(s.Tasks, i, b)
	for _, entry := range []int64{7, 8} {
		r := Report{Key: "failed", Task: "t", Role: Tester, Claim: cTester, Generation: 3, Serving: 3, Entry: entry,
			Commit: "ht", Verdict: VerdictFail, FailedTasks: []string{"b"}, Record: "late", Body: testBody,
			Read: AttestationRead{Task: "t", Entry: entry, Position: 1, Attempt: 2, Head: "ht",
				Inputs: []Input{{Key: "a", Head: "ha"}, {Key: "b", Head: "hb"}}}}
		next, effects := Step(s, NewReport(210, r))
		if !reflect.DeepEqual(b, taskIn(t, next, "b")) || !reflect.DeepEqual(s.Evidence, next.Evidence) || !reflect.DeepEqual(s.Rows, next.Rows) {
			t.Fatalf("report for entry %d changed the current input or ordinary reports: effects=%+v", entry, effects)
		}
		_, again := Step(next, NewSettle(211))
		starts := append(auxiliaryOwes(effects, "t"), auxiliaryOwes(again, "t")...)
		if entry == 7 && len(starts) != 0 || entry == 8 && (len(starts) != 1 || starts[0].Entry != 9 || starts[0].Place != 1) {
			t.Fatalf("entry %d: want a replacement only for the exact mooted entry, got %+v", entry, starts)
		}
	}
}

func TestAnExternalMergeTakesItsOwnGateWithoutRepairingStaleEvidence(t *testing.T) {
	t.Parallel()
	s := auxiliaryGateState()
	i, _ := taskIndex(s.Tasks, "m")
	s.Tasks[i].PullState, s.Tasks[i].PullRepo, s.Tasks[i].PullNumber = PullRequestMerged, "owner/repo", 14
	next, effects := Step(s, NewSettle(200))
	if got := taskIn(t, next, "m"); got.State != TaskDone || got.At != 2 {
		t.Fatalf("the external merge must take M and leave other tasks working: %+v", got)
	}
	if !slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectTakeMerge && f.Step.Task == "m" && f.Merge.Number == 14
	}) {
		t.Fatalf("no exact take of M: %v", kindsOf(effects))
	}
	for _, start := range auxiliaryOwes(effects, "t") {
		if slices.Contains(start.AuxiliaryRead.Inputs, Input{Key: "a", Head: "ha"}) {
			t.Fatalf("the other gate must not reopen a after m merged: %+v", start)
		}
	}
}

func TestOrdinaryNeedsDoNotOweExtraAttestations(t *testing.T) {
	t.Parallel()
	s := auxiliaryGateState()
	i, _ := taskIndex(s.Tasks, "t")
	s.Tasks[i].AttestationTargets = nil
	next, effects := Step(s, NewSettle(200))
	if starts := auxiliaryOwes(effects, "t"); len(starts) != 0 {
		t.Fatalf("t needs a, b and c but names none in attests; got extra starts %+v", starts)
	}
	for _, gate := range []string{"m", "n"} {
		if got := taskIn(t, next, gate); WaitsAtMergeGate(got) {
			t.Fatalf("%s still waits for a step that never attests its input: %+v", gate, got)
		}
	}
}

func TestAnAuxiliaryFailureCannotReturnAnInputThePlanNoLongerNames(t *testing.T) {
	t.Parallel()
	s, effects := Step(auxiliaryGateState(), NewSettle(200))
	if starts := auxiliaryOwes(effects, "t"); len(starts) != 2 || starts[0].Entry != 8 {
		t.Fatalf("the fixture must owe T entries 8 and 4 before the plan changes: %+v", starts)
	}
	attester, _ := taskIndex(s.Tasks, "t")
	s.Tasks[attester].AttestationTargets = []string{"a", "c"}
	before := taskIn(t, s, "b")
	report := Report{Key: "failed-removed-target", Task: "t", Role: Tester, Claim: cTester, Generation: 3,
		Serving: 3, Entry: 8, Commit: "ht", Verdict: VerdictFail, FailedTasks: []string{"b"}, Record: "late",
		Body: testBody, Read: AttestationRead{Task: "t", Entry: 8, Position: 1, Attempt: 2, Head: "ht",
			Inputs: []Input{{Key: "a", Head: "ha"}, {Key: "b", Head: "hb"}}}}
	next, _ := Step(s, NewReport(210, report))
	if got := taskIn(t, next, "b"); !reflect.DeepEqual(got, before) || len(next.Evidence) != 0 {
		t.Fatalf("the removed attester still changed B or recorded evidence: b=%+v evidence=%+v", got, next.Evidence)
	}
}

func TestAStoredAttestationFromARemovedTargetDoesNotHoldTheMerge(t *testing.T) {
	t.Parallel()
	s := auxiliaryGateState()
	i, _ := taskIndex(s.Tasks, "t")
	s.Tasks[i].AttestationTargets = nil
	s.Evidence = []Attestation{{Task: "b", Attester: "t", Position: 1, Entry: 7,
		SourceHead: "hb", ReadHead: "ht", Verdict: VerdictPass}}
	s, effects := Step(s, NewSettle(200))
	if got := taskIn(t, s, "n"); got.At != 2 || got.Wait != "" {
		t.Fatalf("N still waits for evidence the plan no longer declares: %+v (effects %v)", got, kindsOf(effects))
	}
}
