package record

import "github.com/sjawhar/legion/daemon/internal/core/taskwork"

// Readers that need branch ownership but not the step line ask for the same own-work fact.
// A record without steps may be a legacy task whose default implementation was not stored.
const ownWorkSQL = `(exists (select from plan_steps s where s.issue = t.issue and s.generation = t.generation
	and s.task = t.task and s.type = 'implementation')
	or not exists (select from plan_steps s where s.issue = t.issue and s.generation = t.generation and s.task = t.task))`

type taskBranchRow struct {
	Task       string    `json:"task"`
	Branch     string    `json:"branch"`
	Needs      []string  `json:"needs"`
	Merges     bool      `json:"merges"`
	SkipsMerge bool      `json:"skipsMerge"`
	Implements bool      `json:"implements"`
	State      TaskState `json:"state"`
	Place      struct {
		Kind     string `json:"kind"`
		Position int    `json:"position"`
	} `json:"place"`
}

func storedBranchPlan(rows []taskBranchRow) *StoredPlan {
	if len(rows) == 0 {
		return nil
	}
	p := &StoredPlan{Tasks: make([]PlanTask, len(rows)), ownWork: make(map[string]bool, len(rows))}
	for i := range rows {
		row := &rows[i]
		p.Tasks[i] = PlanTask{Task: row.Task, Branch: row.Branch, Needs: row.Needs, Merges: row.Merges,
			SkipsMerge: row.SkipsMerge, State: row.State, Place: TaskPlace{Kind: row.Place.Kind, Position: row.Place.Position}}
		p.ownWork[row.Task] = row.Implements
	}
	return p
}

func (p *StoredPlan) ownsWork(id string) bool {
	if work, known := p.ownWork[id]; known {
		return work
	}
	return stepsImplement(p.Steps[id])
}

func (p *StoredPlan) workGraph() taskwork.Graph[PlanTask] {
	var tasks []PlanTask
	if p != nil {
		tasks = p.Tasks
	}
	return taskwork.New(tasks, func(t *PlanTask) string { return t.Task }, func(t *PlanTask) ([]string, bool) {
		return t.Needs, p == nil || p.ownsWork(t.Task)
	})
}

// NoWork reports that the selected plan holds a task with no implementation or input work.
func (p *StoredPlan) NoWork(id string) bool {
	task, ok := p.TaskOf(id)
	if !ok {
		return false
	}
	work := p.workGraph()
	return !work.HasWork(&task)
}

// CanReviewWithoutPullRequest is used only when the review has no real pull request.
func (p *StoredPlan) CanReviewWithoutPullRequest(id string) bool {
	task, ok := p.TaskOf(id)
	if !ok {
		return false
	}
	work := p.workGraph()
	return task.SkipsMerge || !work.HasWork(&task)
}
