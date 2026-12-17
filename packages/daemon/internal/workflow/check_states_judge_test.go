package workflow

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The rule of a passing check is judgeStates' alone: a check passes when it reads yes at the tested
// head, whatever roles its results came from. A check of the head's set with no state waits, since
// it has no state it ends at, and its kind is not known until its first state. With leaveCI
// true, a check whose state names its CI job's case is no part of the judgement, whatever that
// state is: k3 here. Reading every check, a CI job that has not ended at the head, or whose
// end Dispatch could not read, waits while its state names no result at the current head. At a
// former head it fails and names the new head. Every other state is conclusive, and one that is
// not yes fails and is named with why, a state Dispatch could not read of a check no CI job runs
// among them. A state of a check outside the set is no part of the judgement, and no set held is
// no judgement at all.
func TestJudgeStates(t *testing.T) {
	t.Parallel()
	state := func(check, answer, reason, ciCase string, roles ...string) record.HeldCheckState {
		return record.HeldCheckState{Check: check, State: answer, Reason: reason, CICase: ciCase, Roles: roles}
	}
	held := func(checks []string, states ...record.HeldCheckState) record.HeadStates {
		head := record.HeadStates{Checks: checks, States: map[string]record.HeldCheckState{}}
		for _, s := range states {
			head.States[s.Check] = s
		}
		return head
	}
	failing := func(checks ...record.FailingCheck) testingJudgement { return testingJudgement{Failing: checks} }
	for _, tc := range []struct {
		name string
		head record.HeadStates
		// leaving is the judgement that leaves out each check a CI job runs; all is the one that
		// reads every check, nil where it is the same.
		leaving testingJudgement
		all     *testingJudgement
		movedTo string
	}{
		{"all yes from tester", held([]string{"k1", "k2"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "implementer", "tester")),
			testingJudgement{}, nil, ""},
		{"yes from implementer only", held([]string{"k1"}, state("k1", "yes", "", "", "implementer")),
			testingJudgement{}, nil, ""},
		{"no for fail", held([]string{"k1"}, state("k1", "no", "fail", "")),
			failing(failingOf("k1", "no", "fail")), nil, ""},
		{"unknown for pass_and_fail", held([]string{"k1"}, state("k1", "unknown", "pass_and_fail", "")),
			failing(failingOf("k1", "unknown", "pass_and_fail")), nil, ""},
		// Dispatch published a state it could not compute: a held, conclusive state that is not
		// yes, so the check does not pass, named with its reason.
		{"read_failed", held([]string{"k1"}, state("k1", "unknown", "read_failed", "")),
			failing(failingOf("k1", "unknown", "read_failed")), nil, ""},
		{"a check of the set with no state", held([]string{"k1", "k2"}, state("k1", "yes", "", "", "tester")),
			testingJudgement{Waiting: []string{"k2"}}, nil, ""},
		{"a state of a check outside the set", held([]string{"k1"}, state("k1", "yes", "", "", "tester"), state("k9", "no", "fail", "")),
			testingJudgement{}, nil, ""},
		{"a fail beside a state Dispatch could not read", held([]string{"k1", "k2"}, state("k1", "no", "fail", ""), state("k2", "unknown", "read_failed", "")),
			failing(failingOf("k1", "no", "fail"), failingOf("k2", "unknown", "read_failed")), nil, ""},
		{"a fail beside a check with no state", held([]string{"k1", "k2"}, state("k1", "no", "fail", "")),
			testingJudgement{Waiting: []string{"k2"}, Failing: []record.FailingCheck{failingOf("k1", "no", "fail")}}, nil, ""},
		{"a head with no check", held([]string{}), testingJudgement{}, nil, ""},
		{"yes from ci", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "yes", "", "success", "ci")),
			testingJudgement{}, nil, ""},
		{"no for fail from a failed CI job", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "failure", "ci")),
			testingJudgement{}, &testingJudgement{Failing: []record.FailingCheck{failingOf("k3", "no", "fail")}}, ""},
		{"no for fail from the CI job's own result", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "job_recorded")),
			testingJudgement{}, &testingJudgement{Failing: []record.FailingCheck{failingOf("k3", "no", "fail")}}, ""},
		{"no for no_result with a CI run going on", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "no_result", "not_completed")),
			testingJudgement{}, &testingJudgement{Waiting: []string{"k3"}}, ""},
		// Reading every check, a check a CI job runs whose job has not ended at the head, or whose
		// end Dispatch could not read, waits as one whose run goes on does, while its state names no
		// result: no run of its name on the head, no head Dispatch holds, GitHub not answering, a
		// result of the job that names no repository Dispatch could resolve, and a read that had
		// not started when its batch's bound ended. None of these says the job ended there without
		// a pass, so none sends the work back.
		{"no for no_result with no run of its name on the head", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "no_result", "absent")),
			testingJudgement{}, &testingJudgement{Waiting: []string{"k3"}}, ""},
		{"no for no_result with no head Dispatch holds", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "no_result", "no_head")),
			testingJudgement{}, &testingJudgement{Waiting: []string{"k3"}}, ""},
		{"unknown for read_failed where GitHub did not answer", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "unknown", "read_failed", "github_unreadable")),
			testingJudgement{}, &testingJudgement{Waiting: []string{"k3"}}, ""},
		{"unknown for read_failed where the job's result named no repository Dispatch resolved", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "unknown", "read_failed", "read_failed")),
			testingJudgement{}, &testingJudgement{Waiting: []string{"k3"}}, ""},
		{"no for no_result where the read had not started", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "no_result", "not_started")),
			testingJudgement{}, &testingJudgement{Waiting: []string{"k3"}}, ""},
		// A case this daemon does not know, which a Dispatch released after it can publish, is no
		// job known to have ended: with no result it waits as a run that goes on does, and a fail
		// is a fail.
		{"no for no_result with a case this daemon does not know", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "no_result", "a_case_no_dispatch_writes")),
			testingJudgement{}, &testingJudgement{Waiting: []string{"k3"}}, ""},
		{"no for fail with a case this daemon does not know", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "a_case_no_dispatch_writes")),
			testingJudgement{}, &testingJudgement{Failing: []record.FailingCheck{failingOf("k3", "no", "fail")}}, ""},
		{"unknown for pass_and_fail with a CI run going on", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "unknown", "pass_and_fail", "not_completed", "ci")),
			testingJudgement{}, &testingJudgement{Failing: []record.FailingCheck{failingOf("k3", "unknown", "pass_and_fail")}}, ""},
		{"no for fail with a CI run going on", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "not_completed")),
			testingJudgement{}, &testingJudgement{Failing: []record.FailingCheck{failingOf("k3", "no", "fail")}}, ""},
		{"a fail beside a CI run that goes on with no result", held([]string{"k1", "k3"}, state("k1", "no", "fail", ""), state("k3", "no", "no_result", "not_completed")),
			failing(failingOf("k1", "no", "fail")), &testingJudgement{Waiting: []string{"k3"}, Failing: []record.FailingCheck{failingOf("k1", "no", "fail")}}, ""},
		{"a check with no state, whatever its kind, beside a failed CI job", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "failure", "ci")),
			testingJudgement{Waiting: []string{"k2"}}, &testingJudgement{Waiting: []string{"k2"}, Failing: []record.FailingCheck{failingOf("k3", "no", "fail")}}, ""},
		{"a set of one check a CI job runs, which fails", held([]string{"k3"}, state("k3", "no", "fail", "failure", "ci")),
			testingJudgement{}, &testingJudgement{Failing: []record.FailingCheck{failingOf("k3", "no", "fail")}}, ""},
		{"a fail beside a failed CI job", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "no", "fail", "", "tester"), state("k3", "no", "fail", "failure", "ci")),
			failing(failingOf("k2", "no", "fail")), &testingJudgement{Failing: []record.FailingCheck{failingOf("k2", "no", "fail"), failingOf("k3", "no", "fail")}}, ""},
		{"a check a CI job may run, with no state yet, beside two passes", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "tester")),
			testingJudgement{Waiting: []string{"k3"}}, nil, ""},
		{"the first case: k1 and k2 yes, k3 no for fail, ci_case failure", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "tester"), state("k3", "no", "fail", "failure", "ci")),
			testingJudgement{}, &testingJudgement{Failing: []record.FailingCheck{failingOf("k3", "no", "fail")}}, ""},
		{"the second case: k1 and k2 yes, k3 no for no_result, ci_case not_completed", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "tester"), state("k3", "no", "no_result", "not_completed")),
			testingJudgement{}, &testingJudgement{Waiting: []string{"k3"}}, ""},
		{"the third case: k1 and k2 yes, k3 unknown for pass_and_fail, ci_case not_completed", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "tester"), state("k3", "unknown", "pass_and_fail", "not_completed", "ci")),
			testingJudgement{}, &testingJudgement{Failing: []record.FailingCheck{failingOf("k3", "unknown", "pass_and_fail")}}, ""},
		{"a CI run with no result at a former head", held([]string{"k3"}, state("k3", "no", "no_result", "not_completed")),
			testingJudgement{}, &testingJudgement{Failing: []record.FailingCheck{{Check: "k3", State: "no", Reason: "no_result", MovedTo: headTwo}}}, headTwo},
		{"a check with no state at a former head", held([]string{"k3"}),
			testingJudgement{Waiting: []string{"k3"}}, nil, headTwo},
		{"yes from CI at a former head", held([]string{"k3"}, state("k3", "yes", "", "success", "ci")),
			testingJudgement{}, nil, headTwo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			all := tc.leaving
			if tc.all != nil {
				all = *tc.all
			}
			for _, judged := range []struct {
				leaveCI bool
				want    testingJudgement
			}{{true, tc.leaving}, {false, all}} {
				got, ok := judgeStates(tc.head, judged.leaveCI, tc.movedTo)
				if !ok || !reflect.DeepEqual(got, judged.want) {
					t.Fatalf("judgeStates(leaveCI %t, movedTo %q) = %+v, %t; want %+v, judged", judged.leaveCI, tc.movedTo, got, ok, judged.want)
				}
			}
		})
	}
	t.Run("no set held", func(t *testing.T) {
		for _, leaveCI := range []bool{true, false} {
			if got, judged := judgeStates(record.HeadStates{States: map[string]record.HeldCheckState{"k1": state("k1", "yes", "", "", "tester")}}, leaveCI, ""); judged {
				t.Fatalf("judgeStates(leaveCI %t) of a head with no set = %+v, judged; want no judgement", leaveCI, got)
			}
		}
	})
}

// Each pair of a state of the issue and an event the testing move meets, each its own row, run
// once on a run that takes no fix, whose testing move reads every check (newStatesRig), once
// on a run that takes a fix (statesRigAt marked, record.Store.RunFixesCI), and once on a run that
// takes no fix with the engine's TestingLeavesCI true, so each testing move is held and none is
// skipped. A completion that waits tells the architect once, in
// one phase-finished notice carrying what it waits for as fields; a later event that still leaves
// it waiting tells nothing more. The move decides only once every check it reads holds a conclusive
// state, so a fail waits while another check has no state or a CI run with no result goes on, and
// the notice of a move back carries every check it reads that does not pass, a state Dispatch could
// not read among them. Reading every check, a check whose state names a CI case (k3, or k1 or k2
// where a row puts it in CI) counts as any other; leaving those checks out, it neither holds the
// move nor sends the work back, and a row whose outcome differs then says so in leaving. A check
// of the set with no state holds the move either way, since only its state says whether a CI job
// runs it.
func TestTheTestingMoveStateTable(t *testing.T) {
	t.Parallel()
	k3Failed := inCI(stateOf("k3", "no", "fail", "ci"), "failure")
	reviewing := func(r *statesRig) { assertPhase(r.t, r.pool, phase.Reviewing) }
	// backNaming is the move back to implementing whose notice carries failing (movedBackFailing),
	// and whose task itself names each check of failing and no check of unnamed (taskNames).
	backNaming := func(unnamed []string, failing ...record.FailingCheck) func(r *statesRig) {
		return func(r *statesRig) {
			r.movedBackFailing(headOne, failing...)
			r.taskNames(checkIDs(failing), unnamed...)
		}
	}
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		given func(r *statesRig)
		event func(r *statesRig)
		then  func(r *statesRig)
		// leaving is the outcome on a run that takes a fix, nil where it is then's.
		leaving func(r *statesRig)
		// leavingAll is the outcome with the engine's TestingLeavesCI true on a run that takes no
		// fix, nil where it is leaving's (then's where that is nil too).
		leavingAll func(r *statesRig)
	}{
		{
			name: "testing, tester not completed | a state of k1 at the tested head | held, nothing moves", at: phase.Testing,
			event: func(r *statesRig) { r.states(headOne, 1, passOf("k1", "tester")) },
			then: func(r *statesRig) {
				if k1 := r.held(headOne).States["k1"]; k1.State != "yes" {
					r.t.Fatalf("the daemon holds k1 as %+v, want yes", k1)
				}
				assertPhase(r.t, r.pool, phase.Testing)
				starts := len(superviseRowsOf(r.t, r.pool, "LEGION-208", "start"))
				notices := noticesOf(r.t, r.pool, "LEGION-208", "phase-finished")
				if starts != 0 || len(notices) != 0 {
					r.t.Fatalf("a state before the completion started %d workers and wrote %v", starts, notices)
				}
			},
		},
		{
			name: "testing, tester completed with serial 7, the daemon holds serials through 6 | the completion | waits for the fence, one notice", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), passOf("k1", "tester", "implementer"),
					passOf("k2", "tester", "implementer"), passOf("k1", "tester"), passOf("k2", "tester"))
			},
			event: func(r *statesRig) { r.complete(headOne, 7) },
			then:  func(r *statesRig) { r.waitsFor(headOne, "fence") },
		},
		{
			name: "testing, tester completed with serial 7, all states yes, serial 7 not held | the event of serial 7, yes from tester | reviewing", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), passOf("k1", "tester", "implementer"),
					passOf("k2", "tester", "implementer"), passOf("k1", "tester"), passOf("k2", "tester"))
				r.complete(headOne, 7)
			},
			event: func(r *statesRig) { r.states(headOne, 7, ofSet(passOf("k1", "tester"), "k1", "k2")) },
			then:  func(r *statesRig) { assertPhase(r.t, r.pool, phase.Reviewing) },
		},
		{
			name: "testing, tester completed with serial 7, serials 5 and 7 held, 6 not | the completion | waits for the fence", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 5, passOf("k1", "tester"))
				r.states(headOne, 7, ofSet(passOf("k2", "tester"), "k1", "k2"))
			},
			event: func(r *statesRig) { r.complete(headOne, 7) },
			then:  func(r *statesRig) { r.waitsFor(headOne, "fence") },
		},
		{
			name: "testing, tester completed, no set held | the completion | waits, one notice", at: phase.Testing,
			given: func(r *statesRig) { r.states(headTwo, 1, passOf("k1", "tester")) },
			event: func(r *statesRig) { r.complete(headOne, 1) },
			then:  func(r *statesRig) { r.waitsFor(headOne, "set") },
		},
		{
			name: "testing, tester completed, k1 no for no_result, ci_case not_completed | the completion | waits", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "no", "no_result"), "not_completed"), passOf("k2", "tester"))
			},
			event:   func(r *statesRig) { r.complete(headOne, 2) },
			then:    func(r *statesRig) { r.waitsFor(headOne, "checks", "k1") },
			leaving: reviewing,
		},
		{
			name: "testing, tester completed, k1 no for no_result, ci_case absent | the completion | waits", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "no", "no_result"), "absent"), passOf("k2", "tester"))
			},
			event:   func(r *statesRig) { r.complete(headOne, 2) },
			then:    func(r *statesRig) { r.waitsFor(headOne, "checks", "k1") },
			leaving: reviewing,
		},
		{
			name: "testing, tester completed, k1 unknown for read_failed, ci_case github_unreadable | the completion | waits", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "unknown", "read_failed"), "github_unreadable"), passOf("k2", "tester"))
			},
			event:   func(r *statesRig) { r.complete(headOne, 2) },
			then:    func(r *statesRig) { r.waitsFor(headOne, "checks", "k1") },
			leaving: reviewing,
		},
		{
			name: "testing, tester completed, k1 no for no_result, ci_case not_completed | the state of k1, yes from ci | reviewing", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "no", "no_result"), "not_completed"), passOf("k2", "tester"))
				r.complete(headOne, 2)
			},
			event: func(r *statesRig) { r.states(headOne, 3, ofSet(inCI(passOf("k1", "ci"), "success"), "k1", "k2")) },
			then:  func(r *statesRig) { assertPhase(r.t, r.pool, phase.Reviewing) },
		},
		{
			name: "testing, tester completed, k1 unknown for pass_and_fail, ci_case not_completed | the completion | implementing, the task names k1", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "unknown", "pass_and_fail", "ci"), "not_completed"), passOf("k2", "tester"))
			},
			event:   func(r *statesRig) { r.complete(headOne, 2) },
			then:    func(r *statesRig) { r.movedBackFailing(headOne, failingOf("k1", "unknown", "pass_and_fail")) },
			leaving: reviewing,
		},
		{
			name: "testing, tester completed, k1 no for fail, ci_case not_completed | the completion | implementing, the task names k1", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "no", "fail"), "not_completed"), passOf("k2", "tester"))
			},
			event:   func(r *statesRig) { r.complete(headOne, 2) },
			then:    func(r *statesRig) { r.movedBackFailing(headOne, failingOf("k1", "no", "fail")) },
			leaving: reviewing,
		},
		// k1 and k2 read yes from the tester, and k3 is a check a CI job runs. On a run that takes
		// a fix, and with TestingLeavesCI true, the first three cases go to reviewing at completion;
		// on a run that takes none and reads every check the second waits for k3's event, and the
		// first and third go back naming k3.
		{
			name: "testing, tester completed, k1 and k2 yes, k3 no for fail, ci_case failure | the completion | implementing, the task names k3", at: phase.Testing,
			given:   func(r *statesRig) { r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), k3Failed) },
			event:   func(r *statesRig) { r.complete(headOne, 3) },
			then:    backNaming(nil, failingOf("k3", "no", "fail")),
			leaving: reviewing,
		},
		{
			name: "testing, tester completed, k1 and k2 yes, k3 no for no_result, ci_case not_completed | the completion | waits for k3; the state of k3, no for fail, ci_case failure, then sends it back naming k3", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), inCI(stateOf("k3", "no", "no_result"), "not_completed"))
			},
			event: func(r *statesRig) { r.complete(headOne, 3) },
			then: func(r *statesRig) {
				r.waitsFor(headOne, "checks", "k3")
				r.states(headOne, 4, ofSet(k3Failed, "k1", "k2", "k3"))
				backNaming(nil, failingOf("k3", "no", "fail"))(r)
			},
			leaving: reviewing,
		},
		{
			name: "testing, tester completed, k1 and k2 yes, k3 unknown for pass_and_fail, ci_case not_completed | the completion | implementing, the task names k3", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), inCI(stateOf("k3", "unknown", "pass_and_fail", "ci"), "not_completed"))
			},
			event:   func(r *statesRig) { r.complete(headOne, 3) },
			then:    backNaming(nil, failingOf("k3", "unknown", "pass_and_fail")),
			leaving: reviewing,
		},
		{
			name: "testing, tester completed, k2 no for fail, k3 no for fail, ci_case failure | the completion | implementing, the task names k2 and k3, reading every check; the move waits for the fix k3 opened, in a run that takes a fix; implementing, the task names k2 alone, with TestingLeavesCI true", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), stateOf("k2", "no", "fail", "tester"), k3Failed)
			},
			event:      func(r *statesRig) { r.complete(headOne, 3) },
			then:       backNaming(nil, failingOf("k2", "no", "fail"), failingOf("k3", "no", "fail")),
			leaving:    func(r *statesRig) { r.waitsForItsFix("k3") },
			leavingAll: backNaming([]string{"k3"}, failingOf("k2", "no", "fail")),
		},
		{
			name: "testing, tester completed, k1 and k2 yes, k3 of the set has no state | the completion | waits for k3", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2", "k3"), ofSet(passOf("k2", "tester"), "k1", "k2", "k3"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  func(r *statesRig) { r.waitsFor(headOne, "checks", "k3") },
		},
		// The fifth case whole: the completion waits for k3 with either value, read before the
		// event of k3 arrives, and that event then decides the move.
		{
			name: "testing, tester completed, k1 and k2 yes, k3 of the set has no state, the move waits for k3 | the state of k3, no for fail, ci_case failure | implementing, the task names k3", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2", "k3"), ofSet(passOf("k2", "tester"), "k1", "k2", "k3"))
				r.complete(headOne, 2)
				r.waitsFor(headOne, "checks", "k3")
			},
			event:   func(r *statesRig) { r.states(headOne, 3, ofSet(k3Failed, "k1", "k2", "k3")) },
			then:    backNaming(nil, failingOf("k3", "no", "fail")),
			leaving: reviewing,
		},
		{
			name: "testing, tester completed, the set holds k3 alone, k3 no for fail, ci_case failure | the completion | implementing, the task names k3", at: phase.Testing,
			given:   func(r *statesRig) { r.states(headOne, 1, k3Failed) },
			event:   func(r *statesRig) { r.complete(headOne, 1) },
			then:    backNaming(nil, failingOf("k3", "no", "fail")),
			leaving: reviewing,
		},
		{
			name: "testing, tester completed, k2 has no state | a state of k1 | waits, no second notice", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(intake.DispatchCheckState{}, "k1", "k2"))
				r.complete(headOne, 1)
			},
			event: func(r *statesRig) { r.states(headOne, 2, ofSet(passOf("k1", "tester"), "k1", "k2")) },
			then:  func(r *statesRig) { r.waitsFor(headOne, "checks", "k1", "k2") },
		},
		{
			name: "testing, tester completed, k2 has no state | the state of k2, yes from tester | reviewing", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2"))
				r.complete(headOne, 1)
			},
			event: func(r *statesRig) { r.states(headOne, 2, ofSet(passOf("k2", "tester"), "k1", "k2")) },
			then:  func(r *statesRig) { assertPhase(r.t, r.pool, phase.Reviewing) },
		},
		// Dispatch could not compute k1's state and published that: a held, conclusive state that is
		// not yes, so the issue goes back naming k1 with its reason, and waits for nothing.
		{
			name: "testing, tester completed, k1 unknown for read_failed | the completion | implementing, the task names k1 with read_failed", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, stateOf("k1", "unknown", "read_failed"), passOf("k2", "tester"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  func(r *statesRig) { r.movedBackFailing(headOne, failingOf("k1", "unknown", "read_failed")) },
		},
		{
			name: "testing, tester completed, k1 no for fail, k2 has no state | the completion | waits, the notice names k2", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(stateOf("k1", "no", "fail"), "k1", "k2"))
			},
			event: func(r *statesRig) { r.complete(headOne, 1) },
			then:  func(r *statesRig) { r.waitsFor(headOne, "checks", "k2") },
		},
		{
			name: "testing, tester completed, k1 no for fail, k2 has no state | the state of k2, yes from tester | implementing, the task names k1 alone", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(stateOf("k1", "no", "fail"), "k1", "k2"))
				r.complete(headOne, 1)
			},
			event: func(r *statesRig) { r.states(headOne, 2, ofSet(passOf("k2", "tester"), "k1", "k2")) },
			then:  func(r *statesRig) { r.movedBackFailing(headOne, failingOf("k1", "no", "fail")) },
		},
		{
			name: "testing, tester completed, k1 no for fail, k2 no for no_result, ci_case not_completed | the completion | waits", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, stateOf("k1", "no", "fail"), inCI(stateOf("k2", "no", "no_result"), "not_completed"))
			},
			event:   func(r *statesRig) { r.complete(headOne, 2) },
			then:    func(r *statesRig) { r.waitsFor(headOne, "checks", "k2") },
			leaving: func(r *statesRig) { r.movedBackFailing(headOne, failingOf("k1", "no", "fail")) },
		},
		{
			name: "testing, tester completed | a state of k1, no for fail | implementing, the task names k1", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(passOf("k2", "tester"), "k1", "k2"))
				r.complete(headOne, 1)
			},
			event: func(r *statesRig) { r.states(headOne, 2, ofSet(stateOf("k1", "no", "fail"), "k1", "k2")) },
			then:  func(r *statesRig) { r.movedBackFailing(headOne, failingOf("k1", "no", "fail")) },
		},
		{
			name: "testing, tester completed | a state at another head | held, nothing moves", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2"))
				r.complete(headOne, 1)
			},
			event: func(r *statesRig) { r.states(headTwo, 2, ofSet(passOf("k2", "tester"), "k1", "k2")) },
			then: func(r *statesRig) {
				if k2 := r.held(headTwo).States["k2"]; k2.State != "yes" {
					r.t.Fatalf("the daemon holds k2 at %s as %+v, want yes", headTwo, k2)
				}
				r.waitsFor(headOne, "checks", "k2")
			},
		},
		{
			name: "reviewing | a state of k1, no for fail | held, nothing moves", at: phase.Reviewing,
			given: func(r *statesRig) {
				seedPhase(r.t, r.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: r.tester, HandoffCommit: headOne,
					HandoffRecord: "test-1", HandoffVersion: 1, LastHandoff: "test-1", StatesSerial: new(int64(0)), Summary: "Every check passes."})
			},
			event: func(r *statesRig) { r.states(headOne, 1, stateOf("k1", "no", "fail")) },
			then: func(r *statesRig) {
				if k1 := r.held(headOne).States["k1"]; k1.State != "no" {
					r.t.Fatalf("the daemon holds k1 as %+v, want no", k1)
				}
				assertPhase(r.t, r.pool, phase.Reviewing)
				starts := len(superviseRowsOf(r.t, r.pool, "LEGION-208", "start"))
				notices := noticesOf(r.t, r.pool, "LEGION-208", "phase-finished")
				if starts != 0 || len(notices) != 0 {
					r.t.Fatalf("a state in reviewing started %d workers and wrote %v", starts, notices)
				}
			},
		},
		{
			name: "testing, tester completed with serial 2, serial 1 not held | the late event of serial 1, a sequence below the one held | k1 unchanged, still waits", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 2, ofSet(passOf("k1", "tester"), "k1", "k2"))
				r.complete(headOne, 2)
			},
			event: func(r *statesRig) { r.states(headOne, 1, ofSet(stateOf("k1", "no", "fail"), "k1", "k2")) },
			then: func(r *statesRig) {
				if k1 := r.held(headOne).States["k1"]; k1.State != "yes" || k1.Seq != checkstatetest.Seq(2) {
					r.t.Fatalf("the daemon holds k1 as %+v, want yes at sequence %d", k1, checkstatetest.Seq(2))
				}
				r.waitsFor(headOne, "fence")
			},
		},
		{
			name: "testing, tester completed, k1 no for fail, k2 unknown for read_failed | the completion | implementing, the task names k1 and k2", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, stateOf("k1", "no", "fail"), stateOf("k2", "unknown", "read_failed"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then: func(r *statesRig) {
				r.movedBackFailing(headOne, failingOf("k1", "no", "fail"), failingOf("k2", "unknown", "read_failed"))
			},
		},
	} {
		for _, run := range []struct {
			name     string
			marked   bool
			leaveAll bool
		}{{"takes a fix false", false, false}, {"takes a fix true", true, false}, {"TestingLeavesCI true", false, true}} {
			t.Run(fmt.Sprintf("%s (%s)", tc.name, run.name), func(t *testing.T) {
				r := statesRigAt(t, tc.at, run.marked)
				r.engine.cfg.TestingLeavesCI = run.leaveAll
				if tc.given != nil {
					tc.given(r)
				}
				tc.event(r)
				then := tc.then
				if (run.marked || run.leaveAll) && tc.leaving != nil {
					then = tc.leaving
				}
				if run.leaveAll && tc.leavingAll != nil {
					then = tc.leavingAll
				}
				then(r)
			})
		}
	}
}
