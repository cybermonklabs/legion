package record

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskwork"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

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

// OwnWork reports direct work, treating missing steps as the legacy default implementation.
// A branch-only read supplies this fact without loading steps.
func (p *StoredPlan) OwnWork(id string) bool {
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
		return t.Needs, p == nil || p.OwnWork(t.Task)
	})
}

// NoWork reports that the selected plan holds a task with no implementation or input work.
func (p *StoredPlan) NoWork(id string) bool {
	task := p.taskRow(id)
	if task == nil {
		return false
	}
	work := p.workGraph()
	return !work.HasWork(task)
}

// joinNeed classifies a direct or transitive need using the same graph as its siblings.
func joinNeed(work *taskwork.Graph[PlanTask], need *PlanTask) (empty, merges bool) {
	if need.CarriedUnmerged() {
		return true, false
	}
	hasWork := work.HasWork(need)
	// This task has a needer even when the join reads it through an intermediate task.
	return !hasWork && need.State.StepsPassed(), plan.TaskMerges(need.Block(), true, hasWork)
}

type ReviewMode uint8

const (
	ReviewNeedsPullRequest ReviewMode = iota
	ReviewNoWork
	ReviewBranch
	ReviewNoTarget
	ReviewLatestTaskPullRequest
)

// ReviewModeWithoutPullRequest classifies a task when no pull request decides its review.
func (p *StoredPlan) ReviewModeWithoutPullRequest(id string) ReviewMode {
	task := p.taskRow(id)
	if task == nil {
		return ReviewNeedsPullRequest
	}
	work := p.workGraph()
	hasWork := work.HasWork(task)
	switch {
	case !hasWork:
		return ReviewNoWork
	case !taskwork.ReviewNeedsPullRequest(hasWork, task.SkipsMerge):
		return ReviewBranch
	default:
		return ReviewNeedsPullRequest
	}
}

// ReviewModeForRun selects the review path after the run's pull request and any assignment have
// been resolved. An idle preliminary role may follow its own later pull request, but only a
// recorded review after the last implementation can review an unmerged branch.
func (p *StoredPlan) ReviewModeForRun(role claim.Role, id string, run *Run, hasPullRequest bool) ReviewMode {
	if hasPullRequest {
		return ReviewNeedsPullRequest
	}
	if role == claim.RoleReviewer {
		return p.ReviewModeWithoutPullRequest(id)
	}
	if run.Role != role || !claim.IsPlanRoleName(role) || run.Ref.Kind() != PlaceStep || p == nil {
		return ReviewNoTarget
	}
	steps := p.Steps[id]
	for i := range steps {
		if steps[i].Type != plan.TypeImplementation {
			continue
		}
		position := run.Ref.Position()
		if position < steps[i].Position && run.Mark == RunEnded {
			place := TaskPlace{Kind: PlaceStep, Position: position}
			if current := p.taskRow(id); current != nil && current.Place.Rank() > place.Rank() {
				return ReviewLatestTaskPullRequest
			}
		}
		if position <= steps[i].Position || run.Kept.Type != "" && !run.IsPlanReviewStep() {
			return ReviewNoTarget
		}
		if run.ReviewsAfterImplementation(steps) {
			return p.ReviewModeWithoutPullRequest(id)
		}
		// A review between implementations, or one without an immutable type from a
		// legacy run, still requires a pull request. Neither can certify a branch.
		return ReviewNeedsPullRequest
	}
	return ReviewNoTarget
}
