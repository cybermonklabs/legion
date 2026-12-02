package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The rule of a passing check is judgeStates' alone, read here for a run that takes a fix: a
// check passes when it reads yes at the tested head, whatever roles its results came from. A
// check of the head's set with no state waits, since it has no state it ends at, and its kind is
// not known until its first state. Leaving out the checks a CI job runs, as the testing move
// does, a check whose state names its CI job's case is no part of the judgement, whatever that
// state is: k3 here. Every other state is conclusive, and one that is not yes fails and is named
// with why, a state Dispatch could not read of a check no CI job runs among them. A state of a
// check outside the set is no part of the judgement, and no set held is no judgement at all.
func TestJudgeStates(t *testing.T) {
	t.Parallel()
	state := func(check, answer, reason, ciCase string, roles ...string) record.CheckState {
		return record.CheckState{Check: check, State: answer, Reason: reason, CICase: ciCase, Roles: roles}
	}
	held := func(checks []string, states ...record.CheckState) record.HeadStates {
		head := record.HeadStates{Checks: checks, States: map[string]record.CheckState{}}
		for _, s := range states {
			head.States[s.Check] = s
		}
		return head
	}
	failing := func(checks ...record.FailingCheck) testingJudgement { return testingJudgement{Failing: checks} }
	for _, tc := range []struct {
		name string
		head record.HeadStates
		// want is the judgement, which leaves out each check a CI job runs, as the testing move does.
		want testingJudgement
	}{
		{"all yes from tester", held([]string{"k1", "k2"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "implementer", "tester")),
			testingJudgement{}},
		{"yes from implementer only", held([]string{"k1"}, state("k1", "yes", "", "", "implementer")),
			testingJudgement{}},
		{"no for fail", held([]string{"k1"}, state("k1", "no", "fail", "")),
			failing(failingOf("k1", "no", "fail"))},
		{"unknown for pass_and_fail", held([]string{"k1"}, state("k1", "unknown", "pass_and_fail", "")),
			failing(failingOf("k1", "unknown", "pass_and_fail"))},
		// Dispatch published a state it could not compute: a held, conclusive state that is not
		// yes, so the check does not pass, named with its reason.
		{"read_failed", held([]string{"k1"}, state("k1", "unknown", "read_failed", "")),
			failing(failingOf("k1", "unknown", "read_failed"))},
		{"a check of the set with no state", held([]string{"k1", "k2"}, state("k1", "yes", "", "", "tester")),
			testingJudgement{Waiting: []string{"k2"}}},
		{"a state of a check outside the set", held([]string{"k1"}, state("k1", "yes", "", "", "tester"), state("k9", "no", "fail", "")),
			testingJudgement{}},
		{"a fail beside a state Dispatch could not read", held([]string{"k1", "k2"}, state("k1", "no", "fail", ""), state("k2", "unknown", "read_failed", "")),
			failing(failingOf("k1", "no", "fail"), failingOf("k2", "unknown", "read_failed"))},
		{"a fail beside a check with no state", held([]string{"k1", "k2"}, state("k1", "no", "fail", "")),
			testingJudgement{Waiting: []string{"k2"}, Failing: []record.FailingCheck{failingOf("k1", "no", "fail")}}},
		{"a head with no check", held([]string{}), testingJudgement{}},
		{"yes from ci", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "yes", "", "success", "ci")),
			testingJudgement{}},
		{"no for fail from a failed CI job", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "failure", "ci")),
			testingJudgement{}},
		{"no for fail from the CI job's own result", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "job_recorded")),
			testingJudgement{}},
		{"no for no_result with a CI run going on", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "no_result", "not_completed")),
			testingJudgement{}},
		{"no for no_result with no run of its name on the head", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "no_result", "absent")),
			testingJudgement{}},
		{"no for no_result with no head Dispatch holds", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "no_result", "no_head")),
			testingJudgement{}},
		{"unknown for read_failed where GitHub did not answer", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "unknown", "read_failed", "github_unreadable")),
			testingJudgement{}},
		{"unknown for read_failed where the job's result named no repository Dispatch resolved", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "unknown", "read_failed", "read_failed")),
			testingJudgement{}},
		{"no for no_result where the read had not started", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "no_result", "not_started")),
			testingJudgement{}},
		{"unknown for pass_and_fail with a CI run going on", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "unknown", "pass_and_fail", "not_completed", "ci")),
			testingJudgement{}},
		{"no for fail with a CI run going on", held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "not_completed")),
			testingJudgement{}},
		{"a fail beside a CI run that goes on with no result", held([]string{"k1", "k3"}, state("k1", "no", "fail", ""), state("k3", "no", "no_result", "not_completed")),
			failing(failingOf("k1", "no", "fail"))},
		{"a check with no state, whatever its kind, beside a failed CI job", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "failure", "ci")),
			testingJudgement{Waiting: []string{"k2"}}},
		{"a set of one check a CI job runs, which fails", held([]string{"k3"}, state("k3", "no", "fail", "failure", "ci")),
			testingJudgement{}},
		{"a fail beside a failed CI job", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "no", "fail", "", "tester"), state("k3", "no", "fail", "failure", "ci")),
			failing(failingOf("k2", "no", "fail"))},
		{"a check a CI job may run, with no state yet, beside two passes", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "tester")),
			testingJudgement{Waiting: []string{"k3"}}},
		// The states of the six cases of v-a-conclusive-state-does-not-wait, where k1 and k2 read yes
		// from the tester, as TestTheTestingMoveStateTable moves the issue on them: the first three
		// here, the fourth as "a fail beside a failed CI job", the fifth before the event of k3 as "a
		// check a CI job may run, with no state yet, beside two passes" and after it as the first,
		// and the sixth as "a set of one check a CI job runs, which fails".
		{"the first case: k1 and k2 yes, k3 no for fail, ci_case failure", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "tester"), state("k3", "no", "fail", "failure", "ci")),
			testingJudgement{}},
		{"the second case: k1 and k2 yes, k3 no for no_result, ci_case not_completed", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "tester"), state("k3", "no", "no_result", "not_completed")),
			testingJudgement{}},
		{"the third case: k1 and k2 yes, k3 unknown for pass_and_fail, ci_case not_completed", held([]string{"k1", "k2", "k3"}, state("k1", "yes", "", "", "tester"), state("k2", "yes", "", "", "tester"), state("k3", "unknown", "pass_and_fail", "not_completed", "ci")),
			testingJudgement{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := judgeStates(tc.head, true); !ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("judgeStates = %+v, %t; want %+v, judged", got, ok, tc.want)
			}
		})
	}
	t.Run("no set held", func(t *testing.T) {
		if got, judged := judgeStates(record.HeadStates{States: map[string]record.CheckState{"k1": state("k1", "yes", "", "", "tester")}}, true); judged {
			t.Fatalf("judgeStates of a head with no set = %+v, judged; want no judgement", got)
		}
	})
	// A run that takes no fix reads every check, the ones a CI job runs among them, as the
	// testing move read them before this release (decideTesting, c-unmarked-run-unchanged): a
	// job that ended at the head without a pass fails the step, and one that has not ended there
	// while its state names no result holds it.
	t.Run("a run that takes no fix reads a failed CI job", func(t *testing.T) {
		head := held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", "fail", "failure", "ci"))
		if got, ok := judgeStates(head, false); !ok || !reflect.DeepEqual(got, failing(failingOf("k3", "no", "fail"))) {
			t.Fatalf("judgeStates of a run that takes no fix = %+v, %t; want k3 failing", got, ok)
		}
	})
	t.Run("a run that takes no fix waits for a CI job that has not ended", func(t *testing.T) {
		head := held([]string{"k1", "k3"}, state("k1", "yes", "", "", "tester"), state("k3", "no", reasonNoResult, "not_completed"))
		if got, ok := judgeStates(head, false); !ok || !reflect.DeepEqual(got, testingJudgement{Waiting: []string{"k3"}}) {
			t.Fatalf("judgeStates of a run that takes no fix with a job that has not ended = %+v, %t; want k3 waiting", got, ok)
		}
	})
}

// Each pair of a state of the issue and an event the testing move meets, each its own row, on a
// run that takes a fix (newMarkedStatesRig), whose testing move leaves out each check a CI job
// runs. A completion that waits tells the architect once, in one phase-finished notice carrying
// what it waits for as fields; a later event that still leaves it waiting tells nothing more.
// The move decides only once every check it reads holds a conclusive state, so a fail waits
// while another check has no state, and the notice of a move back carries every check it reads
// that does not pass, a state Dispatch could not read among them. A check whose state names a CI
// case (k3, or k1 or k2 where a row puts it in CI) neither holds the move nor sends the work
// back. A check of the set with no state holds the move, since only its state says whether a CI
// job runs it. A run that takes no fix reads every check instead, which TestJudgeStates' two
// leaveCI=false cases and TestARunThatTakesNoFixReadsEveryCheckAndEndsWithNoWait hold.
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
	}{
		{
			name: "testing, tester not completed | a state of k1 at the tested head | held, nothing moves", at: phase.Testing,
			event: func(r *statesRig) { r.states(headOne, 1, passOf("k1", "tester")) },
			then: func(r *statesRig) {
				if k1 := r.held(headOne).States["k1"]; k1.State != "yes" {
					r.t.Fatalf("the daemon holds k1 as %+v, want yes", k1)
				}
				assertPhase(r.t, r.pool, phase.Testing)
				if r.starts() != 0 || len(r.finished()) != 0 {
					r.t.Fatalf("a state before the completion started %d workers and wrote %v", r.starts(), r.finished())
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
			name: "testing, tester completed, k1 no for no_result, ci_case not_completed | the completion | reviewing, k1 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "no", "no_result"), "not_completed"), passOf("k2", "tester"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  reviewing,
		},
		{
			name: "testing, tester completed, k1 no for no_result, ci_case absent | the completion | reviewing, k1 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "no", "no_result"), "absent"), passOf("k2", "tester"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  reviewing,
		},
		{
			name: "testing, tester completed, k1 unknown for read_failed, ci_case github_unreadable | the completion | reviewing, k1 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "unknown", "read_failed"), "github_unreadable"), passOf("k2", "tester"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  reviewing,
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
			name: "testing, tester completed, k1 unknown for pass_and_fail, ci_case not_completed | the completion | reviewing, k1 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "unknown", "pass_and_fail", "ci"), "not_completed"), passOf("k2", "tester"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  reviewing,
		},
		{
			name: "testing, tester completed, k1 no for fail, ci_case not_completed | the completion | reviewing, k1 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, inCI(stateOf("k1", "no", "fail"), "not_completed"), passOf("k2", "tester"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  reviewing,
		},
		// k1 and k2 read yes from the tester, and k3 is a check a CI job runs: the six cases of
		// v-a-conclusive-state-does-not-wait, in its order. The first three go to reviewing at the
		// completion, at once, since the testing move leaves k3 out; the fourth goes back with a
		// task naming k2 and not k3.
		{
			name: "testing, tester completed, k1 and k2 yes, k3 no for fail, ci_case failure | the completion | reviewing, k3 left out", at: phase.Testing,
			given: func(r *statesRig) { r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), k3Failed) },
			event: func(r *statesRig) { r.complete(headOne, 3) },
			then:  reviewing,
		},
		{
			name: "testing, tester completed, k1 and k2 yes, k3 no for no_result, ci_case not_completed | the completion | reviewing, k3 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), inCI(stateOf("k3", "no", "no_result"), "not_completed"))
			},
			event: func(r *statesRig) { r.complete(headOne, 3) },
			then:  reviewing,
		},
		{
			name: "testing, tester completed, k1 and k2 yes, k3 unknown for pass_and_fail, ci_case not_completed | the completion | reviewing, k3 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), inCI(stateOf("k3", "unknown", "pass_and_fail", "ci"), "not_completed"))
			},
			event: func(r *statesRig) { r.complete(headOne, 3) },
			then:  reviewing,
		},
		{
			name: "testing, tester completed, k2 no for fail, k3 no for fail, ci_case failure | the completion | the move waits for the fix k3 opened", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), stateOf("k2", "no", "fail", "tester"), k3Failed)
			},
			event: func(r *statesRig) { r.complete(headOne, 3) },
			then:  func(r *statesRig) { r.waitsForItsFix("k3") },
		},
		{
			name: "testing, tester completed, k2 no for fail, k3 no for no_result, ci_case not_completed | the completion | implementing, the task names k2 alone, k3 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), stateOf("k2", "no", "fail", "tester"), inCI(stateOf("k3", "no", "no_result"), "not_completed"))
			},
			event: func(r *statesRig) { r.complete(headOne, 3) },
			then:  backNaming([]string{"k3"}, failingOf("k2", "no", "fail")),
		},
		{
			name: "testing, tester completed, k1 and k2 yes, k3 of the set has no state | the completion | waits for k3", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2", "k3"), ofSet(passOf("k2", "tester"), "k1", "k2", "k3"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  func(r *statesRig) { r.waitsFor(headOne, "checks", "k3") },
		},
		// The fifth case whole: the completion waits for k3, read before the event of k3 arrives,
		// and that event, which says a CI job runs k3, then leaves k3 out of the move.
		{
			name: "testing, tester completed, k1 and k2 yes, k3 of the set has no state, the move waits for k3 | the state of k3, no for fail, ci_case failure | reviewing, k3 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2", "k3"), ofSet(passOf("k2", "tester"), "k1", "k2", "k3"))
				r.complete(headOne, 2)
				r.waitsFor(headOne, "checks", "k3")
			},
			event: func(r *statesRig) { r.states(headOne, 3, ofSet(k3Failed, "k1", "k2", "k3")) },
			then:  reviewing,
		},
		{
			name: "testing, tester completed, the set holds k3 alone, k3 no for fail, ci_case failure | the completion | reviewing, k3 left out", at: phase.Testing,
			given: func(r *statesRig) { r.states(headOne, 1, k3Failed) },
			event: func(r *statesRig) { r.complete(headOne, 1) },
			then:  reviewing,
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
			name: "testing, tester completed, k1 no for fail, k2 no for no_result, ci_case not_completed | the completion | implementing, the task names k1, k2 left out", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, stateOf("k1", "no", "fail"), inCI(stateOf("k2", "no", "no_result"), "not_completed"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  func(r *statesRig) { r.movedBackFailing(headOne, failingOf("k1", "no", "fail")) },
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
				seedPhase(r.t, r.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim", HandoffCommit: headOne,
					HandoffRecord: "test-1", HandoffVersion: 1, LastHandoff: "test-1", Summary: "Every check passes."})
			},
			event: func(r *statesRig) { r.states(headOne, 1, stateOf("k1", "no", "fail")) },
			then: func(r *statesRig) {
				if k1 := r.held(headOne).States["k1"]; k1.State != "no" {
					r.t.Fatalf("the daemon holds k1 as %+v, want no", k1)
				}
				assertPhase(r.t, r.pool, phase.Reviewing)
				if r.starts() != 0 || len(r.finished()) != 0 {
					r.t.Fatalf("a state in reviewing started %d workers and wrote %v", r.starts(), r.finished())
				}
			},
		},
		{
			name: "testing, tester completed | a state with a sequence below the one held | nothing changes", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 2, ofSet(passOf("k1", "tester"), "k1", "k2"))
				r.complete(headOne, 2)
			},
			event: func(r *statesRig) { r.states(headOne, 1, ofSet(stateOf("k1", "no", "fail"), "k1", "k2")) },
			then: func(r *statesRig) {
				if k1 := r.held(headOne).States["k1"]; k1.State != "yes" || k1.Seq != checkstatetest.Seq(2) {
					r.t.Fatalf("the daemon holds k1 as %+v, want yes at sequence %d", k1, checkstatetest.Seq(2))
				}
				r.waitsFor(headOne, "checks", "k2")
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
		t.Run(tc.name, func(t *testing.T) {
			r := newMarkedStatesRig(t, tc.at)
			if tc.given != nil {
				tc.given(r)
			}
			tc.event(r)
			tc.then(r)
		})
	}
}
