package workflow

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// On an open next change that has not passed its last step, a defect a version gives back joins
// that same change (D7): the change carries c-after's fail, and its task a, which needs task b,
// done, returns out of its retro carrying the defect its implementer reported there. When its
// attempt is canceled and version 2 removes a, the defect returns (record.DeleteTasks), so
// no generation carries it. The change stands in implementing, and the controller's tick, the
// change's next judge (judgeEachOnChecks, judgeOpenChange), joins the defect to the change
// (joinReasons): the change's generation carries it, the owning architect's next-change notice
// names it, and no second change starts. The change's merge then marks it merged. The fault it
// catches is a given-back defect that the open change's judge leaves to the change after the merge
// (its control: joinReasons carrying no reported defect, which leaves it uncarried after the tick).
func TestADefectAVersionGivesBackJoinsTheOpenChange(t *testing.T) {
	t.Parallel()
	const text = "The retry never stops past its budget."
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	seedTasks(t, rig.pool, waitRoot, changeGeneration,
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, needs: []string{"b"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceRetro}})
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		_, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, waitRoot, changeGeneration, "b"))
		return err
	})
	rig.standIn(waitRoot, phase.Retro, "retro")
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: "implementer-claim"})
	reported := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleImplementer, By: "implementer-claim", Text: text, Head: headTwo})
	if reported.Refusal != nil || reported.Defect == nil {
		t.Fatalf("the report in a's retro on the change = %+v, want it recorded", reported)
	}
	id := reported.Defect.Defect
	mustTake(t, "the retro's return of a", rig.fact(intake.BackwardMove{Issue: waitRoot, Requester: claim.RoleImplementer, To: phase.Implementing,
		Task: "a", Reason: "check c-after has no pass at the head"}))
	rig.stands(waitRoot, phase.Implementing, "in_progress")

	// defect is the reported defect's row, failing the test unless the store holds it once.
	defect := func(when string) defectSeen {
		t.Helper()
		for _, row := range rig.defectRows(waitRoot) {
			if row.id == id {
				return row
			}
		}
		t.Fatalf("the defects %s = %+v, want defect %d among them", when, rig.defectRows(waitRoot), id)
		return defectSeen{}
	}
	if row := defect("after the return"); row.carriedBy != changeGeneration || row.merged {
		t.Fatalf("defect %d after the return = %+v, want it carried by the change, generation %d, for a", id, row, changeGeneration)
	}
	endAttemptBeforeReplan(t, rig, changeGeneration, "a")
	mustTake(t, "version 2", rig.fact(laterVersion(t, waitRoot, changeGeneration, 2, block("b", ""), keyed(t, "c", "", []string{"implementer:c", "tester:c"}, "b"))))
	if row := defect("after version 2 removed a"); row.carriedBy != 0 || row.merged || row.withdrawn {
		t.Fatalf("defect %d after version 2 = %+v, want it given back: open and carried by no generation", id, row)
	}
	if got := rig.issue(waitRoot); got.Phase != phase.Implementing || got.Generation != changeGeneration || got.NextChange != changeGeneration {
		t.Fatalf("%s after version 2 stands in %s at generation %d with change %d open, want change %d open in implementing",
			waitRoot, got.Phase, got.Generation, got.NextChange, changeGeneration)
	}
	told := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))

	rig.fact(intake.ControllerTick{})

	if row := defect("after the tick"); row.carriedBy != changeGeneration || row.merged || row.withdrawn {
		t.Fatalf("defect %d after the tick = %+v, want it joined to the open change: carried by generation %d, open", id, row, changeGeneration)
	}
	notices := noticesOfKind(t, rig.pool, waitRoot, "next-change")
	if len(notices) != told+1 || !strings.Contains(notices[told].Reason, fmt.Sprintf("\n- %d (defect) %s", id, text)) {
		t.Fatalf("the architect's next-change notices after the tick = %+v, want one more than the %d before it, naming defect %d", notices, told, id)
	}
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != changeGeneration || got.NextChanges != 1 {
		t.Fatalf("%s after the tick stands at generation %d with change %d open of %d started, want change %d alone",
			waitRoot, got.Generation, got.NextChange, got.NextChanges, changeGeneration)
	}

	// The change opened a pull request of its own, so c's ready implementation moves to its
	// tester's step, and the tester's pass moves c to its merge.
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44, Branch: claim.IssueBranch(waitRoot),
		Base: "main", HeadSHA: headTwo, Failing: []string{}})
	taskMoves(t, rig.pool, rig.engine, waitRoot, "c", TriggerImplementationReady, "")
	taskMoves(t, rig.pool, rig.engine, waitRoot, "c", TriggerTesterPassed, "")
	rig.stands(waitRoot, phase.Merging, "retro")
	rig.changeMerges(waitRoot, 44, waitLaterMerge, headTwo)
	rig.stands(waitRoot, phase.Verifying, "testing")
	if row := defect("after the change merged"); row.carriedBy != changeGeneration || !row.merged {
		t.Fatalf("defect %d after the change merged = %+v, want it carried by generation %d and merged", id, row, changeGeneration)
	}
}

func endAttemptBeforeReplan(t *testing.T, rig *waitRig, generation uint64, task string) {
	t.Helper()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		runs, err := records.OpenRuns(t.Context(), tx, []string{waitRoot})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Ref.Generation() == generation && run.Ref.Place().Task == task {
				if _, _, err := records.EndRun(t.Context(), tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, waitRoot, generation, task), record.TaskPlace{}, record.TaskWaiting)
	})
}
