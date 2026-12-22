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

// An extra run's failure of a and b returns b, done and not on main, and leaves a where its work is
// on main (PassedHeadOnMain, the fixture's) or was on main by a fact that has since fallen (WasOnMain
// alone): no return takes back work that was on main (R7, neverReturns). The control is a whose work
// was never on main, which goes back to its implementation step too.
//
// The fault it catches: revocable reading only today's on-main facts, so the extra run's failure
// sends a's work that was on main back to its implementation step.
func TestAnAuxiliaryFailureLeavesAnInputWhoseWorkWasOnMain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		fact, was bool
		returned  bool
	}{
		{name: "on main", fact: true},
		{name: "WasOnMain alone", was: true},
		{name: "never on main", returned: true},
	} {
		s, effects := Step(auxiliaryGateState(), NewSettle(200))
		if starts := auxiliaryOwes(effects, "t"); len(starts) != 2 || starts[0].Entry != 8 {
			t.Fatalf("%s: the fixture must owe T entries 8 and 4: %+v", c.name, starts)
		}
		changeTask(t, &s, "a", func(a *Task) { a.PassedHeadOnMain, a.WasOnMain = c.fact, c.was })
		before := taskIn(t, s, "a")
		report := Report{Key: "failed-both", Task: "t", Role: Tester, Claim: cTester, Generation: 3,
			Serving: 3, Entry: 8, Commit: "ht", Verdict: VerdictFail, FailedTasks: []string{"a", "b"}, Record: "late",
			Body: testBody, Read: AttestationRead{Task: "t", Entry: 8, Position: 1, Attempt: 2, Head: "ht",
				Inputs: []Input{{Key: "a", Head: "ha"}, {Key: "b", Head: "hb"}}}}
		next, effects := Step(s, NewReport(210, report))
		if i := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectRefuse }); i >= 0 {
			t.Fatalf("%s: the failure is refused %+v, want it taken: b's work is not on main", c.name, effects[i].Refuse)
		}
		a := taskIn(t, next, "a")
		if c.returned && (a.State != TaskRunning || a.At != 1 || a.Pass != before.Pass+1) {
			t.Errorf("%s: input a is %s at place %d, pass %d; want it returned to its implementation step, pass %d", c.name, a.State, a.At, a.Pass, before.Pass+1)
		}
		if !c.returned && (a.State != before.State || a.At != before.At || a.Pass != before.Pass) {
			t.Errorf("%s: input a is %s at place %d, pass %d; want it left %s at %d, pass %d", c.name, a.State, a.At, a.Pass, before.State, before.At, before.Pass)
		}
		if b := taskIn(t, next, "b"); b.State != TaskRunning || b.At != 1 || b.Pass != 1 {
			t.Errorf("%s: input b is %s at place %d, pass %d; want it returned to its implementation step, pass 1", c.name, b.State, b.At, b.Pass)
		}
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
	if got := taskIn(t, s, "n"); got.At != 2 || got.Wait != WaitAgent {
		t.Fatalf("N still waits for evidence the plan no longer declares: %+v (effects %v)", got, kindsOf(effects))
	}
}

func TestLosingAnAuxiliaryWorkerOwesOnlyItsExactEntryAgain(t *testing.T) {
	t.Parallel()
	s, effects := Step(auxiliaryGateState(), NewSettle(200))
	owes := auxiliaryOwes(effects, "t")
	if len(owes) != 2 || owes[0].Entry != 8 {
		t.Fatalf("need two distinct extra entries, got %+v", owes)
	}
	s.Owed = slices.DeleteFunc(slices.Clone(s.Owed), func(o Owed) bool { return o.Task == "t" && o.Entry == 8 })
	s.OpenRuns = []OpenRun{{Task: "t", Place: 1, Role: Tester, Claim: cTester, Entry: 8, Generation: 3, Auxiliary: true}}
	lost := NewWorkerLost(201, WorkerLost{Claim: cTester, Role: Tester})
	next, effects := Step(s, lost)
	if len(effects) != 2 || effects[0].Kind != EffectOweEntry || effects[1].Kind != EffectOpen {
		t.Fatalf("want only the exact entry owed again, got %v", kindsOf(effects))
	}
	if got := effects[0].Owe; got.Entry != 8 || got.Place != 1 || got.Claim != cTester ||
		!reflect.DeepEqual(got.AuxiliaryRead, owes[0].AuxiliaryRead) {
		t.Fatalf("lost worker's exact read or entry changed: %+v", got)
	}
	if !reflect.DeepEqual(s.Tasks, next.Tasks) || !reflect.DeepEqual(s.Rows, next.Rows) {
		t.Fatal("losing the extra worker changed the ordinary steps")
	}
	if _, duplicate := Step(next, lost); len(duplicate) != 0 {
		t.Fatalf("an extra run already owed again must not restart twice: %v", kindsOf(duplicate))
	}
}

func TestACoReadAttesterCannotHoldAnInputAtTheMergeGate(t *testing.T) {
	t.Parallel()
	for _, merging := range []bool{false, true} {
		s := auxiliaryGateState()
		a, m, tester := taskIn(t, s, "a"), taskIn(t, s, "m"), taskIn(t, s, "t")
		a.PassedHeadOnMain = false
		a.ReadComparedKnown = true
		if merging {
			a.Line = ownHeadMergeLine()
		}
		c := doneInput("c", cImplD, "hc")
		c.State = TaskPassed
		c.ReadComparedKnown = true
		d := Task{ID: "d", State: TaskRunning, Needs: []string{"m"}, Line: implementing("impl-d")}
		tester.Needs, tester.AttestationTargets, tester.Line = []string{"a", "c"}, []string{"a", "c"}, tester.Line[:1]
		tester.At = 1
		u := Task{ID: "u", State: TaskRunning, Needs: []string{"c", "d"}, AttestationTargets: []string{"c", "d"}, Line: tester.Line}
		m.ReadCompared = []Input{{Key: "a", Head: "ha"}, {Key: "attestation:a:t:1", Head: "ht"}}
		m.JoinedInputs = append(slices.Clone(m.ReadCompared), Input{Key: "head:m", Head: "hm"})
		s.Tasks = []Task{a, c, d, m, tester, u}
		s.Evidence = []Attestation{
			{Task: "a", Attester: "t", Position: 1, Entry: 7, SourceHead: "ha", ReadHead: "ht", Verdict: VerdictPass},
			{Task: "c", Attester: "t", Position: 1, Entry: 7, SourceHead: "hc", ReadHead: "ht", Verdict: VerdictPass},
		}
		next, effects := Step(s, NewSettle(201))
		if got := taskIn(t, next, "a"); got.State != TaskPassed || got.PassedHead != "ha" {
			t.Fatalf("settle must not finish A while its co-read attester U has not reported: %+v", got)
		}
		got := taskIn(t, next, "m")
		if merging && !WaitsAtMergeGate(got) {
			t.Fatalf("M gave a self-merging input credit before its own merge: %+v", got)
		}
		if !merging && (got.At != 2 || got.Wait != "") {
			t.Fatalf("U attests only a co-read input, but M is held at %d/%s: %v", got.At, got.Wait, kindsOf(effects))
		}
	}
}
