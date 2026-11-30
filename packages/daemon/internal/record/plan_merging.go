package record

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// Merging returns the sorted IDs of tasks whose work merges by itself under the current plan.
// A left task neither merges nor keeps a task it needs from merging.
func (p *StoredPlan) Merging() []string {
	return p.merging(false, nil)
}

// WorkMerged reports whether a task's pull request is recorded merged in the issue's rows
// (TaskPullRequestRows, in task order). An open, closed unmerged or missing row says no.
func WorkMerged(task string, prs []PullRequest) bool {
	if task == "" || len(prs) == 0 {
		return false
	}
	at, _ := slices.BinarySearchFunc(prs, task, func(pr PullRequest, id string) int {
		return strings.Compare(pr.Task, id)
	})
	for ; at < len(prs) && prs[at].Task == task; at++ {
		if prs[at].State == PullRequestMerged {
			return true
		}
	}
	return false
}

// TasksThatMerge returns the sorted merge slots of the plan: its merge rule over every row,
// including left tasks as they stood, plus tasks with a recorded merge in TaskPullRequestRows.
func (p *StoredPlan) TasksThatMerge(prs []PullRequest) []string {
	return p.merging(true, prs)
}

func (p *StoredPlan) merging(includeLeft bool, prs []PullRequest) []string {
	tasks := make([]plan.Task, 0, len(p.Tasks))
	for i := range p.Tasks {
		row := &p.Tasks[i]
		if !includeLeft && row.State == TaskLeft {
			continue
		}
		task := row.Block()
		task.Merges = task.Merges || WorkMerged(task.ID, prs)
		tasks = append(tasks, task)
	}
	return plan.Merging(tasks)
}
