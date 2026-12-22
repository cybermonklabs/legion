package workflow

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each pair of a state of the issue and an event the testing move meets, each its own row, run
// once with the engine's TestingLeavesCI false, as the daemon wires it, and once true, so both
// testing moves are held and none is skipped. A report that waits tells the architect once, in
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
		// leaving is the outcome with TestingLeavesCI true, nil where it is then's.
		leaving func(r *statesRig)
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
		// k1 and k2 read yes from the tester, and k3 is a check a CI job runs. With
		// TestingLeavesCI true the first three cases go to reviewing at completion; with it
		// false the second waits for k3's event, and the first and third go back naming k3.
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
			name: "testing, tester completed, k2 no for fail, k3 no for fail, ci_case failure | the completion | implementing, the task names k2, and k3 only reading every check", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, passOf("k1", "tester"), stateOf("k2", "no", "fail", "tester"), k3Failed)
			},
			event:   func(r *statesRig) { r.complete(headOne, 3) },
			then:    backNaming(nil, failingOf("k2", "no", "fail"), failingOf("k3", "no", "fail")),
			leaving: backNaming([]string{"k3"}, failingOf("k2", "no", "fail")),
		},
		{
			name: "testing, tester completed, k1 and k2 yes, k3 of the set has no state | the completion | waits for k3", at: phase.Testing,
			given: func(r *statesRig) {
				r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2", "k3"), ofSet(passOf("k2", "tester"), "k1", "k2", "k3"))
			},
			event: func(r *statesRig) { r.complete(headOne, 2) },
			then:  func(r *statesRig) { r.waitsFor(headOne, "checks", "k3") },
		},
		// The fifth case whole: the report waits for k3 with either value, read before the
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
					HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(int64(0)), Summary: "Every check passes."})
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
		for _, leaveCI := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s (TestingLeavesCI %t)", tc.name, leaveCI), func(t *testing.T) {
				r := newStatesRig(t, tc.at)
				r.engine.cfg.TestingLeavesCI = leaveCI
				if tc.given != nil {
					tc.given(r)
				}
				tc.event(r)
				if then := tc.leaving; leaveCI && then != nil {
					then(r)
					return
				}
				tc.then(r)
			})
		}
	}
}
