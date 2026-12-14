package intake

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// LateAttestationReport is the first handoff of the exact stored reviewer run whose rejection
// already returned its inputs. It records the report without rerunning ancestry on repaired work.
func LateAttestationReport(stored *record.StoredPlan, task string, position int, row record.PhaseRow, run record.Run, head string) bool {
	if stored == nil || !stored.TaskAttestations || stored.Implements(task) || run.Role != claim.RoleReviewer {
		return false
	}
	at, ok := stored.TaskOf(task)
	return ok && run.Ref != (record.StepRef{}) && run.Ref.Task() == at.ID && run.Ref.Place() == at.Place.StepPlace(task) &&
		row.StepTask == task && row.StepPlace == position && at.StepWait == record.StepWaitAttestation && at.Place.Position == position &&
		!row.Completed() && run.Entry.Task != "" && row.Decision != nil &&
		row.Decision.State == "changes_requested" && row.Decision.Head == head && head != ""
}
