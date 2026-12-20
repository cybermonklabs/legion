package workflow

import (
	"reflect"
	"slices"
	"testing"
)

// A failed attestation is revoked on the implementation task it attested, and that task goes back
// to its implementer by the ordinary path. A tester's or reviewer's failure returns each input it
// names whose steps passed, done or not, to its last implementation step, and the attester waits
// for attestation. An input whose work is already on main (its own pull request merged) stays,
// since no return of it can carry a fix: the issue records a defect of it, which its next change
// carries, and a failure that names only such inputs holds no task, so the attester goes on as
// after a pass.

// doneInput is task id, done at head after its one implementation step.
func doneInput(id, claim, head string) Task {
	return Task{ID: id, Line: implementing(claim), At: 1, State: TaskDone, PassedHead: head,
		JoinedHead: head, JoinedInputs: []Input{{Key: "head:" + id, Head: head}}}
}

// attesterFail is the failure of the step at place of task, under claim, naming failed as the
// inputs it failed, its read holding inputs at their heads.
func attesterFail(task, claim string, place int64, head string, inputs []Input, failed []string) Report {
	return Report{Key: task + "-fail", Claim: claim, Role: Tester, Task: task, Generation: 3, Serving: 3, Entry: 1,
		Commit: head, Verdict: VerdictFail, Summary: "tests fail", Body: failBody,
		Record: "rec-" + task, Version: 1, Session: "s-tester", FailedTasks: failed,
		Read: AttestationRead{Task: task, Position: place, Entry: 1, Attempt: 1, Head: head, Inputs: inputs}}
}

// owedAt is whether the effects owe a start of task at place, and whether a run ended returning
// there.
func owedAt(effects []Effect, task string, place int64) (owed, ended bool) {
	for _, f := range effects {
		if f.Kind == EffectOweTask && f.Owe.Task == task && f.Owe.Place == place {
			owed = true
		}
		if f.Kind == EffectEndStep && f.Step.Task == task && f.Step.ReturnedTo == place {
			ended = true
		}
	}
	return owed, ended
}

// taskIn is task id of s, failing the test where it holds none.
func taskIn(t *testing.T, s State, id string) Task {
	t.Helper()
	for _, task := range s.Tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("the state holds no task %s", id)
	return Task{}
}

// doneAttesting is attesting with both of task c's inputs done at their passed heads, the own pull
// request of a at pullA and of b at pullB, each at that head.
func doneAttesting(pullA, pullB string) State {
	return with(attesting(), func(s *State) {
		for i, pull := range []string{pullA, pullB} {
			s.Tasks[i].State, s.Tasks[i].PullState, s.Tasks[i].PullHead = TaskDone, pull, s.Tasks[i].PassedHead
		}
	})
}

// cFails is task c's failure at c1 naming failed.
func cFails(failed ...string) Report {
	return cReport(func(r *Report) { cFail(r); r.FailedTasks = failed })
}

// owedTasks is the task of each owe_task among effects, in order.
func owedTasks(effects []Effect) []string {
	var owed []string
	for _, f := range effects {
		if f.Kind == EffectOweTask {
			owed = append(owed, f.Owe.Task)
		}
	}
	return owed
}

// changeTask applies change to task id of s.
func changeTask(t *testing.T, s *State, id string, change func(*Task)) {
	t.Helper()
	i, ok := taskIndex(s.Tasks, id)
	if !ok {
		t.Fatalf("the state holds no task %s", id)
	}
	change(&s.Tasks[i])
}

// A failure of task c that names a, done and not on main, revokes a: a goes back to its
// implementation step and starts through the ordinary entry, owed with why it failed, and c waits
// for attestation, its own step not run again. a's repair passes at a2 and leaves a passed, not
// done, and c joins again at the next attempt, a join that takes a2. Once the runner makes that
// join at c2 and starts c's step again, c's pass there attests a at a2, and once a read proves a's
// own head a2, finishAttested makes a done again.
//
// Planted control: returnAttested returning only an input that stands passed, and falling to
// returnPlace where every failed input is done, leaves a done and runs c's own step again at c1.
func TestAFailureRevokesADoneInputNotOnMain(t *testing.T) {
	t.Parallel()
	got, effects := Step(doneAttesting(PullRequestOpen, PullRequestOpen), NewReport(200, cFails("a")))
	a, c := taskIn(t, got, "a"), taskIn(t, got, "c")
	if a.State != TaskRunning || a.At != 1 || a.Pass != 1 || a.Wait != "" {
		t.Fatalf("input a is %s at place %d, pass %d, waiting for %q; want it running at its implementation step, pass 1, with no wait",
			a.State, a.At, a.Pass, a.Wait)
	}
	if c.State != TaskRunning || c.At != 1 || c.Pass != 0 || c.Wait != WaitAttestation {
		t.Fatalf("task c is %s at place %d, pass %d, waiting for %q; want it at its tester, pass 0, waiting for attestation",
			c.State, c.At, c.Pass, c.Wait)
	}
	if b := taskIn(t, got, "b"); b.State != TaskDone {
		t.Errorf("input b is %s, want it left done: the failure did not name it", b.State)
	}
	if owed := owedTasks(effects); !slices.Equal(owed, []string{"a"}) {
		t.Fatalf("the failure owes the tasks %v, want a alone: %+v", owed, effects)
	}
	owe := effects[slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectOweTask })].Owe
	if why := (FailedInput{Task: "c", Place: 1, Input: "a", Head: "a1"}); owe.Place != 1 || owe.Role != Implementer || !owe.MovedBack || !reflect.DeepEqual(owe.Failed, why) {
		t.Fatalf("a is owed %+v, want its implementer at place 1, moved back, failed %+v", owe, why)
	}

	// a's implementer completes its repair at a2, where the runner reads a's own pull request.
	got.PullRequest = PullRequest{State: PullRequestOpen, Head: "a2", Number: 11, Task: "a"}
	changeTask(t, &got, "a", func(a *Task) { a.PullHead = "a2" })
	repair := Report{Key: "a-impl", Claim: cImplA, Role: Implementer, Task: "a", Generation: 3, Serving: 3, Entry: owe.Entry,
		Commit: "a2", Summary: "implemented", Body: implBody, Record: "rec-a", Version: 2, Session: "s-impl-a"}
	got, effects = Step(got, NewReport(300, repair))
	if a = taskIn(t, got, "a"); a.State != TaskPassed || a.PassedHead != "a2" {
		t.Fatalf("after its repair input a is %s at passed head %s, want passed at a2", a.State, a.PassedHead)
	}
	j := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectJoin })
	if j < 0 || effects[j].Join.Task != "c" || effects[j].Join.Attempt != 2 || effects[j].Join.Place != 1 || effects[j].Join.Role != Tester {
		t.Fatalf("a's repair asks no join of c's tester at attempt 2: %+v", effects)
	}
	joined := []Input{{Key: "a", Head: "a2"}, {Key: "b", Head: "b1"}}
	if heads, ready := joinInputs(got.Tasks, taskIn(t, got, "c")); !ready || !slices.Equal(heads, joined) {
		t.Fatalf("c's join takes %v (ready %t), want %v", heads, ready, joined)
	}

	// The runner makes the join at c2 and starts c's tester again at its next entry.
	got.PullRequest = PullRequest{State: PullRequestOpen, Head: "c2", Number: 12, Task: "c"}
	changeTask(t, &got, "c", func(c *Task) { c.Wait, c.JoinedHead, c.JoinedInputs, c.PullHead = "", "c2", joined, "c2" })
	got.Runs = append(got.Runs, Run{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 2, Given: true})
	again := cReport(func(r *Report) {
		r.Key, r.Entry, r.Commit = "c-pass-2", 2, "c2"
		r.Read = AttestationRead{Task: "c", Position: 1, Entry: 2, Attempt: 2, Head: "c2", Inputs: joined}
	})
	got, effects = Step(got, NewReport(400, again))
	if i := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectRefuse }); i >= 0 {
		t.Fatalf("c's pass at the joined head c2 is refused %+v", effects[i].Refuse)
	}
	if ev, _ := evidenceOf(got.Evidence, "a", "c", 1); ev.Verdict != VerdictPass || ev.SourceHead != "a2" || ev.ReadHead != "c2" {
		t.Fatalf("c's evidence of a is %+v, want a pass of a2 read at c2", ev)
	}
	if a = taskIn(t, got, "a"); a.State != TaskPassed {
		t.Fatalf("input a is %s before a read proves its own head a2, want passed", a.State)
	}

	// The ancestry read proves a's own head a2, comparing the inputs a needs now (none): the loader reads
	// its read:a digest back as ReadComparedKnown.
	changeTask(t, &got, "a", func(a *Task) { a.JoinedInputs, a.ReadComparedKnown = []Input{{Key: "head:a", Head: "a2"}}, true })
	got, _ = Step(got, NewSettle(500))
	if a = taskIn(t, got, "a"); a.State != TaskDone {
		t.Fatalf("input a is %s once its repair is attested and its head proved, want done", a.State)
	}
}

// The control that nothing regressed: t's failure names c alone, which passed, so the failure
// returns c and holds t in its attestation wait as before the rule; a, done and not named, stays.
//
// Planted control: returnAttested returning no input (the loop's filter skipping a passed input)
// leaves c passed.
func TestAFailureOfAPassedInputStillReturnsIt(t *testing.T) {
	t.Parallel()
	report := attesterFail("t", cTester, 1, "t1", []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}, []string{"c"})
	got, effects := Step(integrationOverDone(TaskPassed), NewReport(200, report))
	if task := taskIn(t, got, "t"); task.Wait != WaitAttestation || task.Pass != 0 {
		t.Errorf("task t waits for %q at pass %d after the failure, want the attestation wait at pass 0", task.Wait, task.Pass)
	}
	if c := taskIn(t, got, "c"); c.State != TaskRunning || c.At != 1 || c.Pass != 1 {
		t.Errorf("input c is %s at place %d, pass %d; want it running at its implementation step, pass 1", c.State, c.At, c.Pass)
	}
	if a := taskIn(t, got, "a"); a.State != TaskDone {
		t.Errorf("input a is %s, want it left done: the failure did not name it", a.State)
	}
	if owed := owedTasks(effects); !slices.Equal(owed, []string{"c"}) {
		t.Errorf("the failure owes the tasks %v, want c alone", owed)
	}
}

// A failure whose every named input's work is already on main stands (R7): it is taken, c's evidence
// keeps its fail of each input, the issue records a defect of each that holds c's report, and c goes
// on as after a pass, past its one step: passed, its run ending failed and returning nowhere, with
// nothing returned and no step run again.
//
// Planted controls: the refusal 409 FAILED_INPUTS_ON_MAIN that R7 replaced, unspent and recording
// nothing; a failure taken that records no defect; and one that holds c waiting for an attestation
// no return will bring.
func TestAFailureOfInputsOnMainStandsAndRecordsTheirDefects(t *testing.T) {
	t.Parallel()
	start := doneAttesting(PullRequestMerged, PullRequestMerged)
	got, effects := Step(start, NewReport(200, cFails("a", "b")))
	// The step's agent is told once that its fail stands (tellFailStands, spec v135 "Work on main").
	kinds := []EffectKind{EffectRecordDefect, EffectRecordDefect, EffectRoleMessage, EffectNotice, EffectEndStep, EffectReadInputs}
	if k := effectKinds(effects); !slices.Equal(k, kinds) {
		t.Fatalf("the failure of inputs on main emitted %v, want %v: %+v", k, kinds, effects)
	}
	want := []Defect{
		{Task: "a", Role: Tester, Head: "c1", Why: "Step 1 (tester) of task c of LEG-7 failed task a, whose work is already on main, " +
			"so no return can take it back. Its report (record rec-c): tests fail"},
		{Task: "b", Role: Tester, Head: "c1", Why: "Step 1 (tester) of task c of LEG-7 failed task b, whose work is already on main, " +
			"so no return can take it back. Its report (record rec-c): tests fail"}}
	if defects := recordedDefects(effects); !reflect.DeepEqual(defects, want) {
		t.Errorf("the failure recorded the defects %+v, want %+v", defects, want)
	}
	// Each defect is keyed by the input it fails and that input's head on main (failureKey), never by
	// the attester: two inputs on main are two failures, so two defects.
	var keys []string
	for _, f := range effects {
		if f.Kind == EffectRecordDefect {
			keys = append(keys, f.Defect.FailureKey)
		}
	}
	if want := []string{"LEG-7:3:a::" + start.Tasks[0].PassedHead, "LEG-7:3:b::" + start.Tasks[1].PassedHead}; !slices.Equal(keys, want) {
		t.Errorf("the defects' failure keys are %q, want %q", keys, want)
	}
	if end := effects[slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectEndStep })].Step; end.Task != "c" || end.Result != ResultFailed || end.ReturnedTo != 0 {
		t.Errorf("c's run ended %+v, want it failed, returning nowhere", end)
	}
	if c := taskIn(t, got, "c"); c.State != TaskPassed || c.Pass != 0 || c.Wait != "" {
		t.Errorf("task c is %s at pass %d, waiting for %q; want it passed at pass 0, waiting for nothing", c.State, c.Pass, c.Wait)
	}
	for _, id := range []string{"a", "b"} {
		if input := taskIn(t, got, id); input.State != TaskDone || input.At != 1 || input.Pass != 0 {
			t.Errorf("input %s is %s at place %d, pass %d; want it left done: its work is on main", id, input.State, input.At, input.Pass)
		}
		if ev, _ := evidenceOf(got.Evidence, id, "c", 1); ev.Verdict != VerdictFail || ev.ReadHead != "c1" {
			t.Errorf("c's evidence of %s is %+v, want its fail read at c1", id, ev)
		}
	}
}

// A failure that names a, whose work is on main, and b, done and not on main, revokes b alone: b
// goes back to its implementation step, a stays done, and c waits for attestation.
//
// Planted control: returnAttested without its on-main filter returns a as well.
func TestAFailureOfInputsPartlyOnMainRevokesTheRest(t *testing.T) {
	t.Parallel()
	got, effects := Step(doneAttesting(PullRequestMerged, PullRequestOpen), NewReport(200, cFails("a", "b")))
	if i := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectRefuse }); i >= 0 {
		t.Fatalf("the failure is refused %+v, want it taken: b's work is not on main", effects[i].Refuse)
	}
	if a := taskIn(t, got, "a"); a.State != TaskDone || a.At != 1 || a.Pass != 0 {
		t.Errorf("input a is %s at place %d, pass %d; want it left done: its work is on main", a.State, a.At, a.Pass)
	}
	if b := taskIn(t, got, "b"); b.State != TaskRunning || b.At != 1 || b.Pass != 1 {
		t.Errorf("input b is %s at place %d, pass %d; want it running at its implementation step, pass 1", b.State, b.At, b.Pass)
	}
	if c := taskIn(t, got, "c"); c.Wait != WaitAttestation || c.Pass != 0 {
		t.Errorf("task c waits for %q at pass %d, want the attestation wait at pass 0", c.Wait, c.Pass)
	}
	if owed := owedTasks(effects); !slices.Equal(owed, []string{"b"}) {
		t.Errorf("the failure owes the tasks %v, want b alone", owed)
	}
}

// A failure of a task that implements nothing, at a step that attests inputs, where no failed input
// of the run's entry and join attempt is on record, claims nothing either, and falls to returnPlace
// as a failure of done inputs does: the step the report names, else the failing step itself, which
// runs again. The fixtures are CHECK's kernel-checked witnesses Witnesses/NoFailedInputs: the
// evidence of each named input comes from attempt 2 of the attester's join, later than the failing
// run's, so putAttestation keeps it and the failure records no failed input.
//
// The planted fault Faults/EmptyFailedStays claims such a failure in returnAttested and returns
// nothing: the failed run ends returning nowhere, no start is owed, and no later Settle,
// SettleStart or Restart moves the task again. Both tests below are red there.

// laterPass is the pass of input by attester at position, from attempt 2 of the attester's join,
// read at readHead.
func laterPass(input, attester string, position int64, head, readHead string) Attestation {
	return Attestation{Task: input, Attester: attester, Position: position, Entry: 1, Attempt: 2,
		Verdict: VerdictPass, SourceHead: head, ReadHead: readHead}
}

// own_step_runs_again: the integration task t, whose one step is its tester, fails naming a and c,
// both done, with no failed input on record. Its step runs again: a start is owed at place 1, the
// failed run ends returning there, and t's pass rises to 1.
func TestAnIntegrationTasksFailureWithNoFailedInputRunsItsStepAgain(t *testing.T) {
	t.Parallel()
	start := integrationOverDone(TaskDone)
	start.Evidence = []Attestation{laterPass("a", "t", 1, "a1", "t1"), laterPass("c", "t", 1, "c1", "t1")}
	report := attesterFail("t", cTester, 1, "t1", []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}, []string{"a", "c"})
	got, effects := Step(start, NewReport(200, report))
	task := taskIn(t, got, "t")
	if task.At != 1 || task.State != TaskRunning || task.Wait != "" || task.Pass != 1 {
		t.Errorf("task t stands at place %d, %s, waiting for %q, pass %d; want its tester, running, with no wait, pass 1",
			task.At, task.State, task.Wait, task.Pass)
	}
	if owed, ended := owedAt(effects, "t", 1); !owed || !ended {
		t.Errorf("the failure owes t's tester %t and ends its run returning there %t; want both", owed, ended)
	}
	want := []EffectKind{EffectOweTask, EffectOpen, EffectNotice, EffectEndStep}
	if got := effectKinds(effects); !slices.Equal(got, want) {
		t.Fatalf("the failure's effects are %v, want %v", got, want)
	}
	if effects[3].Step.Result != ResultFailed {
		t.Errorf("the failed run ends %q, want %q", effects[3].Step.Result, ResultFailed)
	}
}

// named_step_entered: task b, a planner then a tester, fails at its tester naming a and the
// planner's step 1 as the place to return to, with no failed input on record. b is entered at
// place 1, its planner owed, and the failed run ends returning there.
func TestAFailureWithNoFailedInputEntersTheStepItsReportNames(t *testing.T) {
	t.Parallel()
	start := plannerThenTester()
	start.Evidence = []Attestation{laterPass("a", "b", 2, "a1", "b1")}
	report := attesterFail("b", cTester, 2, "b1", []Input{{Key: "a", Head: "a1"}}, []string{"a"})
	report.ReturnTo = 1
	got, effects := Step(start, NewReport(200, report))
	b := taskIn(t, got, "b")
	if b.At != 1 || b.State != TaskRunning || b.Pass != 1 {
		t.Errorf("task b stands at place %d, %s, pass %d; want its planner, running, pass 1", b.At, b.State, b.Pass)
	}
	if owed, ended := owedAt(effects, "b", 1); !owed || !ended {
		t.Errorf("the failure owes b's planner %t and ends its run returning there %t; want both", owed, ended)
	}
	i := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectOweTask })
	if i < 0 || effects[i].Owe.Role != Planner {
		t.Errorf("the failure's first owed task is at index %d of %+v, want the planner's", i, effects)
	}
}

// effectKinds is the kind of each effect, in order.
func effectKinds(effects []Effect) []EffectKind {
	kinds := make([]EffectKind, 0, len(effects))
	for _, f := range effects {
		kinds = append(kinds, f.Kind)
	}
	return kinds
}

// recordedDefects is each record_defect among effects, in order, as R7 states it: the task it names,
// the failed step's role, the head its report names and the words that hold the report. The source
// fields the runner ties the mark by are checked by the runner's tests.
func recordedDefects(effects []Effect) []Defect {
	var defects []Defect
	for _, f := range effects {
		if f.Kind == EffectRecordDefect {
			defects = append(defects, Defect{Task: f.Defect.Task, Role: f.Defect.Role, Head: f.Defect.Head, Why: f.Defect.Why})
		}
	}
	return defects
}

// plannerThenTester is W1's state: a is done; b, a planner then a tester that attests, stands at its
// tester and reads a.
func plannerThenTester() State {
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "b1", Number: 12, Task: "b"},
		MovedAt:     100,
		Tasks: []Task{doneInput("a", cImplA, "a1"),
			{ID: "b", Line: []LineStep{
				{Phase: Planning, Role: Planner, Claim: cPlanner, Type: TypePlanning},
				{Phase: Testing, Role: Tester, Claim: cTester, Attests: true, Type: TypeTesting},
			}, At: 2, State: TaskRunning, Needs: []string{"a"}, JoinedHead: "b0",
				JoinedInputs: []Input{{Key: "a", Head: "a0"}}, JoinAttempt: 1, PullState: PullRequestOpen, PullHead: "b1"}},
		Runs: []Run{
			{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "b", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		},
	}
}

// integrationOverDone is LEG-7 whose task t implements nothing and reads a, done, and c, in state:
// t runs its one tester, which attests both.
func integrationOverDone(state TaskState) State {
	c := doneInput("c", cImplB, "c1")
	c.State = state
	return State{
		Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		PullRequest: PullRequest{State: PullRequestOpen, Head: "t1", Number: 12, Task: "t"},
		MovedAt:     100,
		Tasks: []Task{doneInput("a", cImplA, "a1"), c,
			{ID: "t", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true, Type: TypeTesting}},
				At: 1, State: TaskRunning, Needs: []string{"a", "c"}, JoinedHead: "t0",
				JoinedInputs: []Input{{Key: "a", Head: "a0"}, {Key: "c", Head: "c0"}}, JoinAttempt: 1,
				PullState: PullRequestOpen, PullHead: "t1"}},
		Runs: []Run{
			{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "c", Place: 1, Role: Implementer, Claim: cImplB, Entry: 1, Given: true},
			{Task: "t", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Given: true},
		},
	}
}
