package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The owner's fail of its acceptance by complete_step returns the task to the step its returnTo
// names: on `implementer tester acceptance:owner`, the owner's fail of step 3 with returnTo 2,
// applied as the fact the route makes of it (api's ownersAcceptance: a move back to the phase step
// 2 runs as, naming step 2, the run the report named, the report's summary as its reason and its
// commit), puts the task at step 2, the tester's, and the tester's task holds the owner's report.
//
// The control: a fail that returns to the step the plan reads (step 1, the implementer's) puts the
// task at step 1, and the tester is started with no task of this move.
func TestAnOwnersFailedAcceptanceReturnsTheTaskToTheStepItNames(t *testing.T) {
	t.Parallel()
	const report = "the widget renders, but its tests skip the empty case"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "tester", "acceptance:owner")
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(3))

	fail := rootsMoveBack(t, pool, engine, root.Key, plan.RunsAs("tester"), report)
	fail.ReturnTo, fail.Commit = 2, reportedCommit
	if result := applyFacts(t, pool, engine)("owner-fails", fail); result.Refusal != nil {
		t.Fatalf("the owner's fail of its acceptance was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
	if start := lastStartOf(t, pool, root.Key, claim.RoleTester); start.Phase != phase.Testing || !strings.Contains(start.Task, report) {
		t.Fatalf("the tester's start after the owner's fail = %+v, want one in testing whose task holds the owner's report %q", start, report)
	}
}

// A run of the owner's acceptance starts with no report of the run before it on its row, so the
// step after it is told only what the run that passed reported: on `implementer acceptance:owner
// tester`, the owner fails step 2 by complete_step, which writes the verdict fail and its summary
// on the step's row; the work returns to step 1 and comes back to step 2; and the owner passes it
// by a direct sign_off, which writes no verdict. The tester's task of step 3 names no report of
// step 2.
//
// The control: a start of the owner's step that leaves its row's handoff as the run before wrote
// it tells the tester ` Step 2 (acceptance:owner) reported: fail.` and the summary of that fail.
func TestAnOwnersAcceptanceRunAgainKeepsNoReportOfTheRunBefore(t *testing.T) {
	t.Parallel()
	const report = "the widget renders, but its tests skip the empty case"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "acceptance:owner", "tester")
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(2))

	fail := rootsMoveBack(t, pool, engine, root.Key, phase.Implementing, report)
	fail.Commit = reportedCommit
	if result := applyFacts(t, pool, engine)("owner-fails", fail); result.Refusal != nil {
		t.Fatalf("the owner's fail of its acceptance was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleAcceptance); row.Verdict != "fail" || row.Summary != report {
		t.Fatalf("the acceptance's row after the owner's fail holds the verdict %q and the summary %q, want fail and %q", row.Verdict, row.Summary, report)
	}

	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(2))
	pass := rootsSignOff(t, pool, engine, root.Key)
	pass.Direct = true
	if result := applyFacts(t, pool, engine)("owner-signs-off", pass); result.Refusal != nil {
		t.Fatalf("the owner's sign_off of its acceptance was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(3))
	lacks(t, "tester", lastStart(t, pool, root.Key, claim.RoleTester), "(acceptance:owner) "+reportedLabel, report)
}

// The owner's report of its acceptance records its commit as the step's reviewed commit and the
// commit its report carries only where that commit is spelled as a head is (reviewround.IsHead), as
// a review step's completion records its own: on `implementer tester acceptance:owner`, the owner's
// fail by complete_step naming `abc1234`, which names no head, writes its verdict and its summary on
// the acceptance's row and no commit. The control: the same fail naming a full head records it as
// both.
func TestAnOwnersReportRecordsOnlyACommitSpelledAsAHead(t *testing.T) {
	t.Parallel()
	const report = "the widget renders, but its tests skip the empty case"
	for _, tc := range []struct {
		name, commit, recorded string
	}{
		{name: "an abbreviated commit", commit: "abc1234"},
		{name: "control: a full head", commit: reportedCommit, recorded: reportedCommit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedStepsAt(t, pool, root.Key, root.Generation, 1, nil, "implementer", "tester", "acceptance:owner")
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
			assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(3))

			fail := rootsMoveBack(t, pool, engine, root.Key, plan.RunsAs("tester"), report)
			fail.ReturnTo, fail.Commit = 2, tc.commit
			if result := applyFacts(t, pool, engine)("owner-fails", fail); result.Refusal != nil {
				t.Fatalf("the owner's fail of its acceptance was refused: %+v", result.Refusal)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			row := roleRowOf(t, pool, engine, root.Key, claim.RoleAcceptance)
			if row.Verdict != "fail" || row.Summary != report || row.ReviewedHead != tc.recorded || row.HandoffCommit != tc.recorded {
				t.Fatalf("the acceptance's row after the owner's fail naming %q = verdict %q, summary %q, reviewed %q, handoff commit %q; want fail, %q and the commit %q",
					tc.commit, row.Verdict, row.Summary, row.ReviewedHead, row.HandoffCommit, report, tc.recorded)
			}
		})
	}
}
