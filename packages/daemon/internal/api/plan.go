package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

type PlanRegisterResponse struct {
	Plan RegisteredPlan `json:"plan"`
}

type RegisteredPlan struct {
	Version  int                 `json:"version"`
	Added    *[]string           `json:"added,omitempty"`
	Tasks    []RegisteredTask    `json:"tasks"`
	Attempts []RegisteredAttempt `json:"attempts,omitempty"`
}

type RegisteredAttempt struct {
	Task    string `json:"task"`
	TaskKey string `json:"task_key"`
	Attempt string `json:"attempt"`
	State   string `json:"state"`
}

type RegisteredTask struct {
	ID      string        `json:"id"`
	Role    string        `json:"role,omitempty"`
	Agent   string        `json:"agent,omitempty"`
	Model   string        `json:"model,omitempty"`
	Steps   []string      `json:"steps"`
	Needs   *[]string     `json:"needs,omitempty"`
	Running []RunningStep `json:"running,omitempty"`
}

type RunningStep struct {
	Kind  string `json:"kind"`
	Place int    `json:"place"`
	Role  string `json:"role"`
}

type PlanRefusal struct {
	Failure
	Reasons []PlanReason `json:"reasons"`
}

type PlanReason struct {
	Task   string `json:"task"`
	Reason string `json:"reason"`
}

const OwnerPlanContract = 219

func (s *server) writeRefusal(w http.ResponseWriter, r *http.Request, refusal *intake.Refusal) {
	if refusal.Reasons == nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if noter, ok := w.(refusalNoter); ok {
		noter.noteRefusal(refusal.Code)
	}
	reasons := make([]PlanReason, len(refusal.Reasons))
	for i, reason := range refusal.Reasons {
		reasons[i] = PlanReason{Task: reason.Task, Reason: reason.Reason}
	}
	s.writeAnswer(w, r, AnswerRefusal, refusal.Status, PlanRefusal{
		Failure: Failure{Code: refusal.Code, Error: redact.URLCredentials(refusal.Message)},
		Reasons: reasons,
	})
}

func filePinned(recorded, blocks []plan.PlanRole) map[string]plan.PlanRole {
	if len(recorded) == 0 {
		return nil
	}
	blockNames := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		blockNames[block.Name] = true
	}
	var pinned map[string]plan.PlanRole
	for _, role := range recorded {
		if blockNames[role.Name] {
			continue
		}
		if pinned == nil {
			pinned = make(map[string]plan.PlanRole)
		}
		pinned[role.Name] = role
	}
	return pinned
}

// TaskStopRequest is the request body sent by callers of the retired task stop route.
type TaskStopRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Task    string `json:"task"`
}
