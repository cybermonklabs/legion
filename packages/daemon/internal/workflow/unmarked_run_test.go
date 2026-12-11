package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A run that takes no fix is left as it was by the fix beside a step: a release changes no issue
// that runs (dispatch://INFRA-3570 R20), and a run takes a fix only where its tasks are marked,
// which only the first step of a run writes (takeFirstPlan, record.Store.RunFixesCI). Both of the
// fix's changes to a task that runs read that mark, and a run with none is moved as a run with no
// fix is:
//
//   - its testing step reads every check of the tested head's set, the ones a CI job runs among
//     them (judgeStates), so a CI check that fails there sends the work back;
//   - its task's end waits for no check (retroHold's hold for CI), so its last step's pass starts
//     its retro while a CI job of its head still runs, and a failure there opens no fix.
//
// The two go together: the fix answers a CI failure that the testing step leaves out, and the
// hold at the end waits for the fix. Leaving the checks out of a run that has neither would end
// its task with no step that read them.
//
// The control of the hold is the gate taken out of retroHold: the same run is then held before
// its retro for its CI, with no fix to end the hold, and the second part fails. The control of
// the testing step is the gate taken out of decideTesting: the CI check is then left out of a run
// that takes no fix, the step passes, and the first part fails.
func TestARunThatTakesNoFixReadsEveryCheckAndEndsWithNoWait(t *testing.T) {
	t.Parallel()

	t.Run("its testing step reads every check, the one a CI job runs among them", func(t *testing.T) {
		t.Parallel()
		engine := returnEngine()
		engine.cfg.FixesCI = new(false)
		r := newFixRig(t, engine, []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady)
		assertPhase(t, r.pool, phase.Testing)
		r.at(fixHead, passOf("k-unit", "tester"), ciPassing("k-ci2"), inCI(stateOf("k-ci", "no", "fail", "ci"), "failure"))

		r.tested(fixHead, r.serial)

		assertPhase(t, r.pool, phase.Implementing)
	})

	t.Run("its task's end waits for no CI check and opens no fix", func(t *testing.T) {
		t.Parallel()
		engine := returnEngine()
		engine.cfg.FixesCI = new(false)
		r := newFixRig(t, engine, []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady, TriggerTesterPassed)
		r.ciRunsAtTheEnd()

		r.approves()

		r.assertRetroStarted()
		assertStrings(t, "the retro-held notices", r.retroHeld(), nil)

		r.fails(fixHead, "k-ci")

		assertStrings(t, "the fixes", r.fixes(), nil)
		assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "merger", 0)})
		if told := r.ciFailed(); len(told) != 0 {
			t.Fatalf("the ci-failed notices = %+v, want none: no end holds the run, so nothing tells its owner", told)
		}
	})
}
