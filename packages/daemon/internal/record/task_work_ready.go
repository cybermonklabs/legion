package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// TaskWorkReady reads a task's work without manufacturing a pass for a bound reference.
// A binding copy from TaskBindings has already checked whether the child's required merges landed.
func TaskWorkReady(stored *StoredPlan, task string, bindings map[string]SubWorkflow) bool {
	row, ok := stored.TaskOf(task)
	if !ok {
		return false
	}
	if binding, bound := bindings[task]; bound && !binding.View {
		return binding.Started && binding.ReportCurrent && (len(stored.Steps[task]) == 0 || row.State == TaskDone)
	}
	return row.State == TaskDone || stored.TaskAttestations && row.State == TaskPassed
}

// TaskBindings reads bindings of the selected generation, including views. In the returned read
// (not the binding on disk), a report is usable for readiness only when the child's required
// merges have landed as well. A child can report before its merger starts.
func TaskBindings(ctx context.Context, tx pgx.Tx, records Store, stored *StoredPlan) (map[string]SubWorkflow, error) {
	if stored == nil || !hasSubOwnerTasks(stored) {
		return nil, nil
	}
	rows, err := tx.Query(ctx, subWorkflowInForce+` where b.issue = $1 and b.generation = $2`, stored.Version.Issue, int64(stored.Version.Generation))
	if err != nil {
		return nil, fmt.Errorf("read bindings of %s: %w", stored.Version.Issue, err)
	}
	all, err := pgx.CollectRows(rows, scanSubWorkflow)
	if err != nil {
		return nil, fmt.Errorf("read bindings of %s: %w", stored.Version.Issue, err)
	}
	if len(all) == 0 {
		return nil, nil
	}
	bindings := make(map[string]SubWorkflow, len(all))
	for _, binding := range all {
		if !binding.View {
			binding.ReportCurrent = binding.ReportCurrent && stored.SubWorkflowInputs[binding.Task] != nil
			if binding.ReportCurrent && stored.MergesTask(binding.Task) {
				child, err := records.Plan(ctx, tx, binding.Child, binding.ReportedGeneration)
				if err != nil {
					return nil, err
				}
				binding.ReportCurrent = child != nil && child.Version.Version == binding.ReportedVersion && childMergesReady(child)
			}
		}
		bindings[binding.Task] = binding
	}
	return bindings, nil
}

func hasSubOwnerTasks(stored *StoredPlan) bool {
	for _, task := range stored.Tasks {
		if task.Owner != "" {
			return true
		}
	}
	return false
}

func childMergesReady(stored *StoredPlan) bool {
	for _, row := range stored.Tasks {
		// The current report already fences any merges required of a nested child.
		// Its reference has no local merge place.
		if heads, bound := stored.SubWorkflowInputs[row.Task]; bound {
			if heads == nil {
				return false
			}
			continue
		}
		if stored.TaskMerges(row) && (row.Place.Kind != PlaceMerge || row.State != TaskDone) {
			return false
		}
	}
	return true
}
