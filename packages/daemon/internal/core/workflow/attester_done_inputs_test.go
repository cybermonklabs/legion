package workflow

import (
	"reflect"
	"slices"
	"testing"
)

func doneInput(id, claim, head string) Task {
	return Task{ID: id, Line: implementing(claim), At: 1, State: TaskDone, PassedHead: head,
		JoinedHead: head, JoinedInputs: []Input{{Key: "head:" + id, Head: head}}}
}

func attesterFail(task, claim string, place int64, head string, inputs []Input, failed []string) Report {
	return Report{Key: task + "-fail", Claim: claim, Role: Tester, Task: task, Generation: 3, Serving: 3, Entry: 1,
		Commit: head, Verdict: VerdictFail, Summary: "tests fail", Body: failBody,
		Record: "rec-" + task, Version: 1, Session: "s-tester", FailedTasks: failed,
		Read: AttestationRead{Task: task, Position: place, Entry: 1, Attempt: 1, Head: head, Inputs: inputs}}
}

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

func doneAttesting(pullA, pullB string) State {
	return with(attesting(), func(s *State) {
		for i, pull := range []string{pullA, pullB} {
			s.Tasks[i].State, s.Tasks[i].PullState, s.Tasks[i].PullHead = TaskDone, pull, s.Tasks[i].PassedHead
		}
	})
}

func cFails(failed ...string) Report {
	return cReport(func(r *Report) { cFail(r); r.FailedTasks = failed })
}

func owedTasks(effects []Effect) []string {
	var owed []string
	for _, f := range effects {
		if f.Kind == EffectOweTask {
			owed = append(owed, f.Owe.Task)
		}
	}
	return owed
}

func changeTask(t *testing.T, s *State, id string, change func(*Task)) {
	t.Helper()
	i, ok := taskIndex(s.Tasks, id)
	if !ok {
		t.Fatalf("the state holds no task %s", id)
	}
	change(&s.Tasks[i])
}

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

	got.PullRequest = PullRequest{State: PullRequestOpen, Head: "a2", Number: 11, Task: "a"}
	changeTask(t, &got, "a", func(a *Task) { a.PullHead = "a2" })
	repair := Report{Key: "a-impl", Claim: cImplA, Role: Implementer, Task: "a", Generation: 3, Serving: 3, Entry: owe.Entry,
		Commit: "a2", Summary: "implemented", Body: implBody, Record: "rec-a", Version: 2, Session: "s-impl-a"}
	got, effects = Step(got, NewReport(300, repair))
	if a = taskIn(t, got, "a"); a.State != TaskPassed || a.PassedHead != "a2" {
		t.Fatalf("after its repair input a is %s at passed head %s, want passed at a2", a.State, a.PassedHead)
	}
	restarted := taskIn(t, got, "c")
	j := slices.IndexFunc(effects, func(f Effect) bool { return f.Kind == EffectStartCarriedTask })
	if j < 0 || effects[j].CarriedTask != "c" || restarted.JoinAttempt != 2 || restarted.At != 1 {
		t.Fatalf("a's repair did not restart c's tester at attempt 2: %+v; effects %+v", restarted, effects)
	}
	joined := []Input{{Key: "a", Head: "a2"}, {Key: "b", Head: "b1"}}
	if restarted.Wait != "" || restarted.JoinedHead != "" || !slices.Equal(restarted.JoinedInputs, joined) {
		t.Fatalf("c's restart recorded %+v, want no wait or prepared head and inputs %v", restarted, joined)
	}

	got.PullRequest = PullRequest{State: PullRequestOpen, Head: "c2", Number: 12, Task: "c"}
	changeTask(t, &got, "c", func(c *Task) { c.PullHead = "c2" })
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

	changeTask(t, &got, "a", func(a *Task) { a.JoinedInputs, a.ReadComparedKnown = []Input{{Key: "head:a", Head: "a2"}}, true })
	got, _ = Step(got, NewSettle(500))
	if a = taskIn(t, got, "a"); a.State != TaskDone {
		t.Fatalf("input a is %s once its repair is attested and its head proved, want done", a.State)
	}
}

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

func TestAFailureOfInputsOnMainStandsAndRecordsTheirDefects(t *testing.T) {
	t.Parallel()
	got, effects := Step(doneAttesting(PullRequestMerged, PullRequestMerged), NewReport(200, cFails("a", "b")))
	kinds := []EffectKind{EffectRecordDefect, EffectRecordDefect, EffectNotice, EffectEndStep, EffectReadInputs}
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
	if end := effects[3].Step; end.Task != "c" || end.Result != ResultFailed || end.ReturnedTo != 0 {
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

func laterPass(input, attester string, position int64, head, readHead string) Attestation {
	return Attestation{Task: input, Attester: attester, Position: position, Entry: 1, Attempt: 2,
		Verdict: VerdictPass, SourceHead: head, ReadHead: readHead}
}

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

func effectKinds(effects []Effect) []EffectKind {
	kinds := make([]EffectKind, 0, len(effects))
	for _, f := range effects {
		kinds = append(kinds, f.Kind)
	}
	return kinds
}

func recordedDefects(effects []Effect) []Defect {
	var defects []Defect
	for _, f := range effects {
		if f.Kind == EffectRecordDefect {
			defects = append(defects, Defect{Task: f.Defect.Task, Role: f.Defect.Role, Head: f.Defect.Head, Why: f.Defect.Why})
		}
	}
	return defects
}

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
