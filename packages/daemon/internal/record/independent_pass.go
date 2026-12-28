package record

import (
	"slices"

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

// mergedImplementationsOf finds the task's own implementation and any joined implementations
// that still need delivery to the protected branch.
func (p *StoredPlan) mergedImplementationsOf(task string, onProtectedBase map[string]bool) []string {
	var included []string
	for _, id := range p.ImplementationInputs(task) {
		if !onProtectedBase[id] {
			included = append(included, id)
		}
	}
	if p.Implements(task) && !slices.Contains(included, task) {
		included = append(included, task)
	}
	return included
}

// EveryMergedImplementationIndependent checks the implementations included in the merge.
func (p *StoredPlan) EveryMergedImplementationIndependent(task string, evidence []Attestation, onProtectedBase map[string]bool) bool {
	return len(p.MissingIndependentPasses(task, evidence, onProtectedBase)) == 0
}

// MissingIndependentPasses names the implementations whose current independent pass the merge lacks.
func (p *StoredPlan) MissingIndependentPasses(task string, evidence []Attestation, onProtectedBase map[string]bool) []string {
	var missing []string
	for _, id := range p.mergedImplementationsOf(task, onProtectedBase) {
		if !p.IndependentPassStands(id, evidence) {
			missing = append(missing, id)
		}
	}
	return missing
}
