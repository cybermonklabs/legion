package record

import "github.com/sjawhar/legion/daemon/internal/core/taskwork"

// Readers that need branch ownership but not the step line read whether a task implements or
// binds a child. A record without steps may be a legacy task whose default steps were not stored.
const ownImplementationSQL = `exists (select from plan_steps s where s.issue = t.issue and s.generation = t.generation
	and s.task = t.task and s.type = 'implementation')
	or not exists (select from plan_steps s where s.issue = t.issue and s.generation = t.generation and s.task = t.task)`
const boundOwnWorkSQL = ` or exists (select from sub_workflows b where b.issue = t.issue and b.generation = t.generation and b.task = t.task and not b.view)`
const ownWorkSQL = "(" + ownImplementationSQL + boundOwnWorkSQL + ")"

type taskBranchRow struct {
	Task       string    `json:"task"`
	Branch     string    `json:"branch"`
	Needs      []string  `json:"needs"`
	Merges     bool      `json:"merges"`
	SkipsMerge bool      `json:"skipsMerge"`
	Owner      string    `json:"owner"`
	PartOf     string    `json:"partOf"`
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
			SkipsMerge: row.SkipsMerge, Owner: row.Owner, PartOf: row.PartOf,
			State: row.State, Place: TaskPlace{Kind: row.Place.Kind, Position: row.Place.Position}}
		p.ownWork[row.Task] = row.Implements
	}
	return p
}

func (p *StoredPlan) ownsWork(id string) bool {
	if work, known := p.ownWork[id]; known {
		return work
	}
	_, bound := p.SubWorkflowInputs[id]
	return bound || stepsImplement(p.Steps[id])
}

func (p *StoredPlan) workGraph() taskwork.Graph[PlanTask] {
	var tasks []PlanTask
	if p != nil {
		tasks = p.Tasks
	}
	var parents map[string]bool
	hasParts := func(id string) bool {
		if parents == nil {
			parents = make(map[string]bool)
			for i := range tasks {
				if parent := tasks[i].PartOf; parent != "" {
					parents[parent] = true
				}
			}
		}
		return parents[id]
	}
	return taskwork.New(tasks, func(t *PlanTask) string { return t.Task }, func(t *PlanTask) ([]string, bool) {
		return t.Needs, p.ownsWork(t.Task) || t.Owner != "" && hasParts(t.Task)
	})
}

// NoWork reports that a task supplies no implementation, bound child, parts, or work from needs.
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
