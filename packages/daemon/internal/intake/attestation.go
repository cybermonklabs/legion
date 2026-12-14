package intake

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// AttestationReport refuses ambiguous failures before the route applies any fact. The workflow
// repeats this check against its locked read. A single input is unambiguous without a list.
func AttestationReport(stored *record.StoredPlan, task string, position int, failed []string, fails bool) ([]string, *Refusal) {
	inputs := stored.AttestedInputs(task, position)
	bad := func(code, why string) ([]string, *Refusal) {
		return nil, &Refusal{Status: 409, Code: code, Message: why + ". Nothing was recorded."}
	}
	if len(inputs) == 0 {
		if len(failed) > 0 {
			return bad("FAILED_TASKS_UNEXPECTED", "this step attests no implementation inputs")
		}
		return nil, nil
	}
	if !fails && len(failed) > 0 {
		return bad("FAILED_TASKS_NEED_FAILURE", "a passing report cannot name failedTasks")
	}
	seen := make(map[string]bool, len(failed))
	for _, id := range failed {
		if !slices.Contains(inputs, id) || seen[id] {
			return bad("FAILED_TASK_INVALID", fmt.Sprintf("failedTasks names %q, which is not a distinct implementation input of task %s", id, task))
		}
		seen[id] = true
	}
	if fails && len(failed) == 0 {
		if len(inputs) != 1 {
			return bad("FAILED_TASKS_REQUIRED", fmt.Sprintf("task %s reads implementation tasks %v; its failure must identify every failed input with failedTasks", task, inputs))
		}
		return inputs, nil
	}
	return failed, nil
}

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

// CorrectedAttestationReport supplies identities a completed read could not know were needed
// until its rejection arrived. It may reuse that read's record, but not another entry or head.
func CorrectedAttestationReport(stored *record.StoredPlan, task string, position int, row record.PhaseRow, fact HandoffComplete) bool {
	if stored == nil || !stored.TaskAttestations || stored.Implements(task) || fact.Role != claim.RoleReviewer {
		return false
	}
	return row.StepTask == task && row.StepPlace == position && len(stored.AttestedInputs(task, position)) > 1 && len(fact.FailedTasks) > 0 && row.Completed() &&
		row.Decision != nil && row.Decision.State == "changes_requested" && row.Decision.Head == fact.Commit &&
		row.HandoffCommit == fact.Commit && row.HandoffRecord == fact.HandoffRecord && row.HandoffVersion == fact.HandoffVersion
}
