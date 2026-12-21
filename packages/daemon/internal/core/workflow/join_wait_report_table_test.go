package workflow

import (
	"cmp"
	"fmt"
	"reflect"
	"testing"
)

// joinWaitingSays is the refusal rule 9b answers for work, a task of an issue or an issue alone.
func joinWaitingSays(work string) string {
	return work + " waits for its join, so its step has no run until the join ends: this completion is of a run " +
		"from before the join, and it reports no step that stands. Nothing was recorded; end this turn without completing"
}

// joinWaitState is the copy's Faults/LateReportJoinWait.lean lateWait: a is done at head-a; x needs a and stands at
// place 1, its planner's step, which attests nothing; the run of x's planner at entry 1 is in the record. With wait, x
// runs and waits for its join at attempt 1 with no joined head and that run is not open, as a rejoin or a re-added
// task leaves it; with open, x waits for nothing and the run is open; with stopped, x is held, as the core reads a
// stopped task, and waits for nothing.
func joinWaitState(wait, open, stopped, attests bool) State {
	input := LineStep{Phase: Implementing, Role: Implementer, Claim: "ia", Implements: true}
	planner := LineStep{Phase: Planning, Role: Planner, Claim: "p"}
	impl := LineStep{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}
	x := Task{ID: "x", Line: []LineStep{planner, impl}, At: 1, State: TaskRunning, Needs: []string{"a"}, JoinAttempt: 1}
	if wait {
		x.Wait = WaitJoin
	}
	if stopped {
		x.State = TaskHeld
	}
	s := State{Issue: "L-1", Generation: 3, Owner: "L-1/architect", RunningAgentsKnown: true, LastEffect: 4,
		Attests: attests,
		Tasks:   []Task{{ID: "a", Line: []LineStep{input}, At: 1, State: TaskDone, PassedHead: "head-a"}, x},
		Runs:    []Run{{Task: "x", Place: 1, Role: Planner, Claim: "p", Entry: 1, Given: true, Phase: Planning}},
	}
	if open {
		s.OpenRuns = []OpenRun{{Generation: 3, Task: "x", Place: 1, Role: Planner, Claim: "p", Entry: 1}}
	}
	return s
}

// Rule 9b: a current report of a task that waits for its join is refused 409 HANDOFF_JOIN_WAITING, its key unspent,
// whatever the step's type and whether the plan attests. The completion of x's planner's run from before the join must
// leave the state as it was but for the allocator: x at place 1, still waiting for its join. A core without the rule
// takes it and moves x to place 2 with no wait and joined head "".
//
// The controls: the same report while the run is open and x waits for nothing is taken (x moves to place 2); a stopped
// x's report is refused HANDOFF_NOT_CURRENT_PHASE, its key spent.
//
// JoinWaits, which the completion route reads to write no handoff record of a report the core refuses for its join
// wait, holds of the report exactly where x waits for its join.
func TestALateReportOfATaskWaitingForItsJoinIsRefused(t *testing.T) {
	t.Parallel()
	report := Report{Key: "planner-late", Claim: "p", Role: Planner, Task: "x", Generation: 3, Serving: 3, Entry: 1,
		Record: "rec-plan", Version: 1, Session: "s-p", Body: "plan"}
	for _, tc := range []struct {
		name                         string
		wait, open, stopped, attests bool
		code                         string
		spent                        bool
		at                           int64
	}{
		{name: "x waits for its join, a plan that does not attest", wait: true, code: "HANDOFF_JOIN_WAITING", at: 1},
		{name: "x waits for its join, a plan that attests", wait: true, attests: true, code: "HANDOFF_JOIN_WAITING", at: 1},
		{name: "control: the run open, no wait", open: true, spent: true, at: 2},
		{name: "control: x stopped", stopped: true, code: "HANDOFF_NOT_CURRENT_PHASE", spent: true, at: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := joinWaitState(tc.wait, tc.open, tc.stopped, tc.attests)
			if waits := JoinWaits(start, report); waits != tc.wait {
				t.Errorf("%s: JoinWaits = %t, want %t", tc.name, waits, tc.wait)
			}
			s, effects := Step(start, NewReport(200, report))
			code := ""
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					code = e.Refuse.Code
				}
			}
			x := s.Tasks[1]
			spent := false
			for _, a := range s.Applied {
				spent = spent || a.Key == report.Key
			}
			t.Logf("%s: effects %d, refusal %q, key spent %t; x %s at %d, wait %q, joined head %q, join attempt %d",
				tc.name, len(effects), code, spent, x.State, x.At, x.Wait, x.JoinedHead, x.JoinAttempt)
			if code != tc.code || spent != tc.spent || x.At != tc.at {
				t.Errorf("%s: refusal %q, key spent %t, x at %d; want refusal %q, key spent %t, x at %d",
					tc.name, code, spent, x.At, tc.code, tc.spent, tc.at)
			}
			if tc.code == "HANDOFF_JOIN_WAITING" {
				want := []Effect{refuse(start.LastEffect+1, 409, "HANDOFF_JOIN_WAITING", joinWaitingSays("task x of L-1"))}
				whole := with(start, func(w *State) { w.LastEffect++ })
				if !reflect.DeepEqual(effects, want) || !reflect.DeepEqual(s, whole) {
					t.Errorf("%s: effects\n%s\nstate\n%s\nwant the one refusal and the state as it was but for its effect id",
						tc.name, encoded(effects), encoded(s))
				}
			}
		})
	}
}

// The completion route reads the report's own task and entry, as the core does, not the claim's newest run: after x
// enters its join wait, the same claim p starts task b's planner run at entry 2. x's planner's completion of its run at
// entry 1, naming task x, is still the report rule 9b refuses, and JoinWaits holds of it; were the claim's newest run
// read, it would name b, which waits for nothing. The control: the claim's own report of b's open run, naming b, is
// not one JoinWaits holds of, and rule 9b does not refuse it.
func TestJoinWaitsReadsTheReportsTaskNotTheClaimsNewestRun(t *testing.T) {
	t.Parallel()
	s := joinWaitState(true, false, false, false)
	b := Task{ID: "b", Line: []LineStep{{Phase: Planning, Role: Planner, Claim: "p"}}, At: 1, State: TaskRunning}
	s.Tasks = append(s.Tasks, b)
	s.Runs = append(s.Runs, Run{Task: "b", Place: 1, Role: Planner, Claim: "p", Entry: 2, Given: true, Phase: Planning})
	s.OpenRuns = []OpenRun{{Generation: 3, Task: "b", Place: 1, Role: Planner, Claim: "p", Entry: 2}}
	late := Report{Key: "planner-late", Claim: "p", Role: Planner, Task: "x", Generation: 3, Serving: 3, Entry: 1,
		Record: "rec-plan", Version: 1, Session: "s-p", Body: "plan"}
	ofB := late
	ofB.Key, ofB.Task, ofB.Entry = "planner-b", "b", 2
	for _, tc := range []struct {
		name      string
		report    Report
		joinWaits bool
		code      string
	}{
		{"x's late report, the claim's newest run b's", late, true, "HANDOFF_JOIN_WAITING"},
		{"control: the claim's report of b's open run", ofB, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if waits := JoinWaits(s, tc.report); waits != tc.joinWaits {
				t.Errorf("JoinWaits = %t, want %t", waits, tc.joinWaits)
			}
			_, effects := Step(s, NewReport(200, tc.report))
			code := ""
			for _, e := range effects {
				if e.Kind == EffectRefuse {
					code = e.Refuse.Code
				}
			}
			if tc.code != "" && code != tc.code || tc.code == "" && code == "HANDOFF_JOIN_WAITING" {
				t.Errorf("the report was answered %q; want %q", code, cmp.Or(tc.code, "no HANDOFF_JOIN_WAITING"))
			}
		})
	}
}

// Rule 9a comes before rule 9b, and each refuses only its own case. Task a's line is `other tester`,
// two testing steps, and a stands at step 1. The other role's report of a's own run at step 1 is
// placed (rule 9a passes it); while a waits for its join, rule 9b refuses it. The tester's report of
// a's run at step 2 is of another place: rule 9a refuses it HANDOFF_NOT_CURRENT_STEP whether or not a
// waits for its join, before rule 9b reads it. Every refusal is unspent and leaves the state as it was
// but for its effect id. The control: the other role's report while a waits for nothing is taken, and
// a moves to its tester's step.
//
// JoinWaits holds of both reports while a waits for its join, the one rule 9a refuses among them: a
// report it holds of is refused, by rule 9b or a rule before it. It holds of neither while a waits
// for nothing.
func TestRule9aAnd9bEachRefuseOnlyTheirOwnCase(t *testing.T) {
	t.Parallel()
	other := olRun("a", 1, "other", rpOther, 1)
	tester := olRun("a", 2, Tester, cTester, 1)
	waiting := func(s State) State {
		return with(s, func(w *State) { w.Tasks[0].Wait, w.Tasks[0].JoinAttempt = WaitJoin, 1 })
	}
	otherPass := olReport("other-pass", rpOther, "other", "a", 1, VerdictPass, "other on a", 0)
	testerFail := olReport("tester-fail", cTester, Tester, "a", 1, VerdictFail, "tests on a", 0)
	testerFail.Body = testBody
	notCurrentStep := fmt.Sprintf("the %s's completion is not of the run of step 1 of task a of %s, where the task stands; "+
		"this completion changed nothing: %s", Tester, issueKey, NotCurrentStepInstruction)
	for _, tc := range []struct {
		name      string
		start     State
		report    Report
		code      string
		words     string
		joinWaits bool
	}{
		{"rule 9b: a waits for its join, the other role's report of a's run at step 1",
			waiting(rpState(rpTesting(), 1, false, other, tester)), otherPass,
			"HANDOFF_JOIN_WAITING", joinWaitingSays("task a of " + issueKey), true},
		{"rule 9a before 9b: a waits for its join, the tester's report of a's run at step 2",
			waiting(rpState(rpTesting(), 1, false, other, tester)), testerFail,
			"HANDOFF_NOT_CURRENT_STEP", notCurrentStep, true},
		{"rule 9a: a waits for nothing, the tester's report of a's run at step 2",
			rpState(rpTesting(), 1, false, other, tester), testerFail,
			"HANDOFF_NOT_CURRENT_STEP", notCurrentStep, false},
		{"control: a waits for nothing, the other role's report of a's run at step 1",
			rpState(rpTesting(), 1, false, other, tester), otherPass, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if waits := JoinWaits(tc.start, tc.report); waits != tc.joinWaits {
				t.Errorf("JoinWaits = %t, want %t", waits, tc.joinWaits)
			}
			got, effects := Step(tc.start, NewReport(200, tc.report))
			if tc.code == "" {
				for _, e := range effects {
					if e.Kind == EffectRefuse {
						t.Fatalf("the report was refused %s %q, want it taken", e.Refuse.Code, e.Refuse.Words)
					}
				}
				if a := taskIn(t, got, "a"); a.At != 2 || a.State != TaskRunning {
					t.Errorf("task a after the report is %s at place %d; want running at place 2", a.State, a.At)
				}
				return
			}
			want := []Effect{refuse(tc.start.LastEffect+1, 409, tc.code, tc.words)}
			if !reflect.DeepEqual(effects, want) {
				t.Errorf("the report emitted\n%s\nwant\n%s", encoded(effects), encoded(want))
			}
			if whole := with(tc.start, func(w *State) { w.LastEffect++ }); !reflect.DeepEqual(got, whole) {
				t.Errorf("the refusal left the state\n%s\nwant it as it was but for its effect id, the key unspent\n%s",
					encoded(got), encoded(whole))
			}
		})
	}
}
