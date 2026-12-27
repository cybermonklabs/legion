package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// planAuthors are the agents that wrote an implementation of the task, read from its implementing
// steps. It reports known false where the task has no implementing step or one of them names no
// agent: an author the plan cannot name cannot be compared with an attester.
func planAuthors(stored *record.StoredPlan, task string) (authors []string, known bool) {
	if stored == nil {
		return nil, false
	}
	wrote := false
	for _, step := range stored.Steps[task] {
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

// attesterAgent is the agent of the step an attestation was made at. It reads the plan's agent,
// never the run's claim, which in this engine is the role's and carries no authorship.
func attesterAgent(stored *record.StoredPlan, a record.Attestation) string {
	if stored == nil {
		return ""
	}
	for _, step := range stored.Steps[a.Attester] {
		if step.Position == a.Position {
			return string(step.AgentName())
		}
	}
	return ""
}

// independentPassStands maps the stored plan and its evidence into the one decision both gates
// ask, core.IndependentPassStands. It reads records and decides nothing of its own.
func independentPassStands(stored *record.StoredPlan, task string, evidence []record.Attestation) bool {
	row, ok := stored.TaskOf(task)
	if !ok {
		return false
	}
	return independentPassStandsAt(stored, task, row.PassedHead, evidence)
}

func independentPassStandsAt(stored *record.StoredPlan, task, head string, evidence []record.Attestation) bool {
	authors, known := planAuthors(stored, task)
	var passes []core.AttestedPass
	for _, a := range evidence {
		if a.Task != task {
			continue
		}
		passes = append(passes, core.AttestedPass{Agent: attesterAgent(stored, a),
			Current: stored.CurrentAttestationPass(a, head)})
	}
	return core.IndependentPassStands(authors, known, passes)
}

// mergedImplementationsOf are the implementations a merge of the task actually includes: those it
// joined that are not already on main, and its own where it implements. The core's
// mergedImplementations says why a delivered input is not included.
func mergedImplementationsOf(stored *record.StoredPlan, task string, onMain map[string]bool) []string {
	var included []string
	for _, id := range stored.ImplementationInputs(task) {
		if !onMain[id] {
			included = append(included, id)
		}
	}
	if stored.Implements(task) && !slices.Contains(included, task) {
		included = append(included, task)
	}
	return included
}

// everyMergedImplementationIndependent reports whether every implementation the merge includes
// holds a current pass from a named agent that wrote none of it.
func everyMergedImplementationIndependent(stored *record.StoredPlan, task string, evidence []record.Attestation, onMain map[string]bool) bool {
	return len(MissingIndependentPasses(stored, task, evidence, onMain)) == 0
}

// MissingIndependentPasses names the implementations whose current independent pass the merge lacks.
func MissingIndependentPasses(stored *record.StoredPlan, task string, evidence []record.Attestation, onProtectedBase map[string]bool) []string {
	var missing []string
	for _, id := range mergedImplementationsOf(stored, task, onProtectedBase) {
		if !independentPassStands(stored, id, evidence) {
			missing = append(missing, id)
		}
	}
	return missing
}
