package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func failedTasksKey(tasks []string) string {
	ordered := slices.Clone(tasks)
	slices.Sort(ordered)
	encoded, _ := json.Marshal(ordered)
	return ":failedTasks:" + string(encoded)
}

// currentAtStep says whether role's completion is current where its task stands, the one
// completion the workflow attests and judges failed inputs of (workflow's completionAttestations):
// of the phase the task stands at, where its claim ran a run of a known phase, and from the role of
// the step there. Any other is of a step the task has left, so that step's wait, inputs and
// failed inputs are not its own, and the workflow records or refuses it.
func (p completionPosition) currentAtStep(role claim.Role) bool {
	if p.ran && p.completion != p.phase {
		return false
	}
	step, ok := record.StepAt(p.steps, p.at)
	return !ok || step.Role == string(role)
}

// readAttestation does GitHub I/O before the fact lock. An unchanged joined read already has
// ancestry evidence from the outbox. Every other read must contain each recorded source SHA;
// a failed read is refused, so no completion can silently turn an outage into a passing proof.
func (s *server) readAttestation(w http.ResponseWriter, r *http.Request, p completionPosition, head string, entry int64, role claim.Role) (*intake.AttestationRead, bool) {
	if p.plan == nil || !p.plan.TaskAttestations || p.at.Kind != record.PlaceStep {
		return nil, true
	}
	step, ok := record.StepAt(p.steps, p.at)
	if !ok || !record.AttestingStep(step) && step.Type != plan.TypeImplementation || !p.currentAtStep(role) {
		return nil, true
	}
	task, _ := p.plan.TaskOf(p.task)
	row := p.roleRow(role)
	if intake.LateAttestationReport(p.plan, p.task, p.at.Position, row, p.roleEntry(role), head) {
		return nil, true
	}
	if task.StepWait != record.StepWaitNone {
		s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_WAITING", fmt.Sprintf("this step waits (%s) and accepts no completion; nothing was recorded", task.StepWait))
		return nil, false
	}
	inputs, ready := p.plan.CompletionInputs(p.task, p.at.Position)
	if !ready {
		s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_INPUT_RUNNING", "An input has no usable recorded pass. Nothing was recorded.")
		return nil, false
	}
	if len(inputs) == 0 {
		return nil, true
	}
	if head == "" {
		s.writeFailure(w, r, http.StatusBadRequest, "ATTESTATION_HEAD_REQUIRED", "an attesting completion must name the commit it read; nothing was recorded")
		return nil, false
	}
	proof := &intake.AttestationRead{Task: p.task, Position: p.at.Position, Entry: entry, Attempt: task.JoinAttempt, Head: head, Inputs: inputs}
	var github githubrest.Client
	for id, source := range inputs {
		if source == head || task.JoinedHead == head && task.JoinedInputs[id] == source {
			continue
		}
		if github.Token == "" {
			if s.tokens == nil {
				s.writeFailure(w, r, http.StatusBadGateway, "ATTESTATION_READ_FAILED", "GitHub token source is unavailable; nothing was recorded; retry this completion")
				return nil, false
			}
			repo, err := p.issue.Repository()
			if err == nil {
				repo = s.serving(repo)
				lease, mintErr := s.tokens.Token(r.Context(), appauth.Implement, repo.Owner())
				err = mintErr
				github = githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repo)}
			}
			if err != nil {
				s.writeFailure(w, r, http.StatusBadGateway, "ATTESTATION_READ_FAILED", fmt.Sprintf("could not read input ancestry: %v; nothing was recorded; retry this completion", err))
				return nil, false
			}
		}
		comparison, err := github.Compare(r.Context(), source, head)
		if err != nil {
			s.writeFailure(w, r, http.StatusBadGateway, "ATTESTATION_READ_FAILED", fmt.Sprintf("could not compare input %s at %s with read head %s: %v; nothing was recorded; retry this completion", id, source, head, err))
			return nil, false
		}
		switch comparison.Status {
		case "ahead", "identical":
		case "behind", "diverged":
			s.writeFailure(w, r, http.StatusConflict, "ATTESTATION_OLD_HEAD", fmt.Sprintf("read head %s does not contain input %s at %s; nothing was recorded", head, id, source))
			return nil, false
		default:
			s.writeFailure(w, r, http.StatusBadGateway, "ATTESTATION_READ_FAILED", "GitHub returned an unknown comparison status; nothing was recorded; retry this completion")
			return nil, false
		}
	}
	return proof, true
}
