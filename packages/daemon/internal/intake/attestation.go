package intake

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// LateAttestationReport is the first handoff of the exact stored reviewer run whose rejection
// already returned its inputs. It records the report without rerunning ancestry on repaired work.
// A reviewer joined to the task's standing step reports from its own place within that join.
func LateAttestationReport(stored *record.StoredPlan, task string, position int, row record.PhaseRow, run record.Run, head string) bool {
	if stored == nil || !stored.TaskAttestations || stored.Implements(task) || run.Role != claim.RoleReviewer {
		return false
	}
	at, ok := stored.TaskOf(task)
	if !ok || run.Ref == (record.StepRef{}) || run.Ref.Task() != at.ID ||
		run.Ref.Place() != (record.StepPlace{Task: task, Kind: record.PlaceStep, Place: position}) ||
		row.StepTask != task || row.StepPlace != position || at.StepWait != record.StepWaitAttestation ||
		!lateAttestationPlace(stored.Steps[task], at.Place, position) {
		return false
	}
	return !row.Completed() && run.Entry.Task != "" && row.Decision != nil &&
		row.Decision.State == "changes_requested" && row.Decision.Head == head && head != ""
}

// lateAttestationPlace holds the report to the standing step, or to a later step joined to it.
func lateAttestationPlace(steps []record.PlanStep, standing record.TaskPlace, position int) bool {
	if standing.Kind != record.PlaceStep || standing.Position < 1 || position < standing.Position {
		return false
	}
	if position == standing.Position {
		return true
	}
	for at := standing.Position + 1; at <= position; at++ {
		step, ok := record.StepAt(steps, record.TaskPlace{Kind: record.PlaceStep, Position: at})
		if !ok || !step.Together {
			return false
		}
	}
	return true
}
