package record

import "github.com/cybermonklabs/legion/packages/daemon/internal/plan"

// Merging returns the sorted IDs of tasks whose work merges by itself under the current plan.
// A left task neither merges nor keeps a task it needs from merging.
func (p *StoredPlan) Merging() []string {
	tasks := make([]plan.Task, 0, len(p.Tasks))
	for i := range p.Tasks {
		row := &p.Tasks[i]
		if row.State == TaskLeft {
			continue
		}
		tasks = append(tasks, row.Block())
	}
	return plan.Merging(tasks)
}
