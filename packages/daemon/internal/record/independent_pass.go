package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// ImplementationAuthors names the agents of a task's implementation steps.
// The authors are unknown if the task implements nothing or any implementation step has no agent.
func (p *StoredPlan) ImplementationAuthors(task string) (authors []string, known bool) {
	if p == nil {
		return nil, false
	}
	wrote := false
	for _, step := range p.Steps[task] {
		if step.Type != plan.TypeImplementation {
			continue
		}
		wrote = true
		name := string(step.AgentName())
		if name == "" {
			return nil, false
		}
		if !slices.Contains(authors, name) {
			authors = append(authors, name)
		}
	}
	return authors, wrote
}

// AttesterAgent names the plan agent of the step that made the attestation.
func (p *StoredPlan) AttesterAgent(a Attestation) string {
	if p == nil {
		return ""
	}
	for _, step := range p.Steps[a.Attester] {
		if step.Position == a.Position {
			return string(step.AgentName())
		}
	}
	return ""
}

// IndependentPassStands checks the recorded implementation head.
func (p *StoredPlan) IndependentPassStands(task string, evidence []Attestation) bool {
	row, ok := p.TaskOf(task)
	if !ok {
		return false
	}
	return p.IndependentPassStandsAt(task, row.PassedHead, evidence)
}

// IndependentPassStandsAt supplies the stored authorship and current evidence to the core decision.
func (p *StoredPlan) IndependentPassStandsAt(task, head string, evidence []Attestation) bool {
	authors, known := p.ImplementationAuthors(task)
	var passes []core.AttestedPass
	for _, a := range evidence {
		if a.Task != task {
			continue
		}
		passes = append(passes, core.AttestedPass{Agent: p.AttesterAgent(a),
			Current: p.CurrentAttestationPass(a, head)})
	}
	return core.IndependentPassStands(authors, known, passes)
}

// ReadStandsOnPull tests the standing joined read against the actual pull request head.
func (p *StoredPlan) ReadStandsOnPull(task PlanTask, pr *PullRequest, evidence []Attestation) bool {
	return p.ReadStands(task, evidence) &&
		(pr == nil || pr.AttestationRead(task.Generation).AttestationForward().Covers(task.JoinedHead, pr.HeadSHA))
}

// IndependentPassForDelivery keeps a pass at its implementation source when its joined read
// still covers delivery. At the same delivered head, any pass also needs that joined read.
func (p *StoredPlan) IndependentPassForDelivery(task PlanTask, pr *PullRequest, evidence []Attestation) (head string, stands, joinedReadHeld bool) {
	head = task.PassedHead
	stands = p.IndependentPassStandsAt(task.Task, head, evidence)
	if IssueMerged(pr) && pr.Task == task.Task {
		readStands := p.ReadStandsOnPull(task, pr, evidence)
		if pr.HeadSHA == head {
			return head, stands, !readStands
		}
		if !stands || !readStands {
			head = pr.HeadSHA
			stands = p.IndependentPassStandsAt(task.Task, head, evidence)
		}
	}
	return head, stands, false
}

// WaitsAtMergeGate distinguishes the final-step gate from waits after failed earlier steps.
func (p *StoredPlan) WaitsAtMergeGate(task string) bool {
	row, ok := p.TaskOf(task)
	merging, _ := p.MergingTask()
	return ok && row.Place.Kind == PlaceStep &&
		core.WaitsAtMergeGate(row.StepWait == StepWaitAttestation, task == merging, int64(row.Place.Position), int64(len(p.Steps[task])))
}

// AttestationPullRequest uses the pull named by the latest run at the task's place.
// A task without a run there uses the own-pull lookup, as it does at the merge gate.
func AttestationPullRequest(ctx context.Context, tx pgx.Tx, store Store, issue Issue, task PlanTask,
	leftBehind func(*Issue, *PullRequest) bool,
) (*PullRequest, error) {
	pr, ran, err := store.PullRequestRowOfLatestRun(ctx, tx, task.ID, task.Place)
	if err != nil {
		return nil, err
	}
	if !ran {
		return store.PullRequestRowOfTask(ctx, tx, task.ID)
	}
	if pr != nil && leftBehind(&issue, pr) {
		return nil, nil
	}
	return pr, nil
}

// ProtectedAttestationTasks reads the protected delivery facts the engine and state share.
func ProtectedAttestationTasks(ctx context.Context, tx pgx.Tx, store Store, issue Issue, tasks []PlanTask,
	leftBehind func(*Issue, *PullRequest) bool,
) (map[string]bool, error) {
	on := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		pr, err := AttestationPullRequest(ctx, tx, store, issue, task, leftBehind)
		if err != nil {
			return nil, err
		}
		on[task.Task] = IssueMergedOnto(pr, issue.DefaultBranch)
	}
	return on, nil
}

// IndependentPassRequirement identifies the implementation and head that lack a pass.
type IndependentPassRequirement struct {
	Task string
	Head string
}

// MergeImplementations names the implementation work included in the task's delivery.
func (p *StoredPlan) MergeImplementations(task string, onProtectedBase map[string]bool) []string {
	return core.MergeImplementations(task, p.Implements(task), p.ImplementationInputs(task), func(id string) bool {
		return onProtectedBase[id]
	})
}

// EveryMergedImplementationIndependent checks the implementations included in the merge.
func (p *StoredPlan) EveryMergedImplementationIndependent(task string, evidence []Attestation, onProtectedBase map[string]bool) bool {
	return len(p.MissingIndependentPasses(task, evidence, onProtectedBase)) == 0
}

// MissingIndependentPasses names the implementations whose current independent pass the merge lacks.
func (p *StoredPlan) MissingIndependentPasses(task string, evidence []Attestation, onProtectedBase map[string]bool) []string {
	var missing []string
	for _, id := range p.MergeImplementations(task, onProtectedBase) {
		if !p.IndependentPassStands(id, evidence) {
			missing = append(missing, id)
		}
	}
	return missing
}
