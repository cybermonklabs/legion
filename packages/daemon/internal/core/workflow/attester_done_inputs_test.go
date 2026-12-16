package workflow

import (
	"slices"
	"testing"
)

// Main's ruling of 2026-12-16 (INFRA-3570), under the owner's rule that no run reaches a dead end:
// a tester's or reviewer's failure that names inputs, every one of them done, does not wait for
// attestation. No return can take a done input's work back, so a wait that returns nothing waits
// for a pass that never comes; the failure falls to returnPlace instead (the first implementation
// step before it, else the step itself). A named input that passed returns as it did, and an input
// that never passed leaves the wait as it was.
//
// W1 and W2 are red before the rule (returnAttested claimed the failure and held the wait); the
// control holds either way. The planted fault that catches them is the wait put back: returnAttested
// claiming a failure whose inputs are all done.

// doneInput is task id, done at head after its one implementation step.
func doneInput(id, claim, head string) Task {
	return Task{ID: id, Line: implementing(claim), At: 1, State: TaskDone, PassedHead: head,
		JoinedHead: head, JoinedInputs: []Input{{Key: "head:" + id, Head: head}}}
}

// attesterFail is the failure of the step at place of task, under claim, naming failed as the
// inputs it failed, its read holding inputs at their heads.
func attesterFail(task, claim string, place int64, head string, inputs []Input, failed []string) Report {
	return Report{Key: task + "-fail", Claim: claim, Role: Tester, Task: task, Generation: 3, Serving: 3, Entry: 1,
		Commit: head, Verdict: VerdictFail, Summary: "tests fail", Body: failBody, Write: WriteWritten,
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

// W1: a task that implements nothing, whose line is its planner then its tester, fails at the
// tester naming its one input a, which is done. The failure claims nothing, so it falls to
// returnPlace: no step of the task implements, so the tester's own step runs again, its run ends
// returning there, a start is owed, and a is left done.
//
// Main's W1 named a task whose line is its implementer then its tester, attesting a. No such
// failure exists in this core: a task that implements attests its own work alone and never its
// inputs (attestedInputs, attest.go:1012), so a failure that names an input is always a failure of
// a task that implements nothing, and returnPlace then finds no implementation step before it and
// answers its own place. That shape is this case, with a planner before the tester to show the
// return passes over a step that does not implement.
func TestAFailureOfDoneInputsGoesBackToTheImplementationStep(t *testing.T) {
	t.Parallel()
	start := plannerThenTester()
	report := attesterFail("b", cTester, 2, "b1", []Input{{Key: "a", Head: "a1"}}, []string{"a"})
	got, effects := Step(start, NewReport(200, report))
	b := taskIn(t, got, "b")
	if b.At != 2 || b.State != TaskRunning || b.Wait != "" {
		t.Errorf("task b stands at place %d, %s, waiting for %q; want its tester, running, with no wait", b.At, b.State, b.Wait)
	}
	if owed, ended := owedAt(effects, "b", 2); !owed || !ended {
		t.Errorf("the failure owes b's tester %t and ends its run returning there %t; want both", owed, ended)
	}
	if a := taskIn(t, got, "a"); a.State != TaskDone || a.At != 1 {
		t.Errorf("task a is %s at place %d after the failure, want it left done at its own place", a.State, a.At)
	}
}

// W2: the integration task t, whose one step is its tester, fails naming both the tasks it reads,
// a and c, which are done. No step of t implements, so its own step runs again: the failed run ends
// returning there and a new start is owed.
func TestAnIntegrationTasksFailureOfDoneInputsRunsItsStepAgain(t *testing.T) {
	t.Parallel()
	start := integrationOverDone(TaskDone)
	report := attesterFail("t", cTester, 1, "t1", []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}, []string{"a", "c"})
	got, effects := Step(start, NewReport(200, report))
	task := taskIn(t, got, "t")
	if task.At != 1 || task.State != TaskRunning || task.Wait != "" {
		t.Errorf("task t stands at place %d, %s, waiting for %q; want its tester, running, with no wait", task.At, task.State, task.Wait)
	}
	if task.Pass != 1 {
		t.Errorf("task t's Pass is %d after the failure, want 1: its step runs again", task.Pass)
	}
	if owed, ended := owedAt(effects, "t", 1); !owed || !ended {
		t.Errorf("the failure owes t's tester %t and ends its run returning there %t; want both", owed, ended)
	}
}

// The control of W2: input c passed rather than done, so a return can still take its work back. The
// failure returns c and holds t in its attestation wait, as it did before the rule.
func TestAFailureOfAPassedInputStillWaitsForAttestation(t *testing.T) {
	t.Parallel()
	start := integrationOverDone(TaskPassed)
	report := attesterFail("t", cTester, 1, "t1", []Input{{Key: "a", Head: "a1"}, {Key: "c", Head: "c1"}}, []string{"a", "c"})
	got, _ := Step(start, NewReport(200, report))
	if task := taskIn(t, got, "t"); task.Wait != WaitAttestation {
		t.Errorf("task t waits for %q after the failure, want the attestation wait: an input that passed can still go back", task.Wait)
	}
	if c := taskIn(t, got, "c"); c.State != TaskRunning || c.At != 1 {
		t.Errorf("input c is %s at place %d, want it running at its implementation step: the failure returns it", c.State, c.At)
	}
	if a := taskIn(t, got, "a"); a.State != TaskDone {
		t.Errorf("input a is %s, want it left done: no return takes a done input's work back", a.State)
	}
}

// Main's ruling of 2026-12-16 11:25Z (INFRA-3570): a failure of a task that implements nothing, at
// a step that attests inputs, where no failed input of the run's entry and join attempt is on
// record, claims nothing either, and falls to returnPlace as a failure of done inputs does: the
// step the report names, else the failing step itself, which runs again. The fixtures are CHECK's
// kernel-checked witnesses Witnesses/NoFailedInputs (INFRA-6532): the evidence of each named input
// comes from attempt 2 of the attester's join, later than the failing run's, so putAttestation
// keeps it and the failure records no failed input.
//
// Before the rule (Faults/EmptyFailedStays) returnAttested claimed such a failure and returned
// nothing: the failed run ended returning nowhere, no start was owed, and no later Settle,
// SettleStart or Restart moved the task again. Both tests below are red there.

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
