package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// readClaimTask answers the read form for any claim, a controller's and a role of the project's own
// among them. A declared wait goes beside the task rather than in place of it: the plugin decides
// that an agent which waits stays quiet, and still shows it a message that ends the wait.
func (s *server) readClaimTask(w http.ResponseWriter, r *http.Request, m *supervise.Machine, c supervise.Claim) {
	current, err := m.CurrentTask(r.Context(), c)
	if err != nil {
		s.claimFailure(w, r, "a read of the claim's current task", c.Token, err)
		return
	}
	if current.Held != "" {
		s.writeAnswer(w, r, AnswerClaimTaskRead, http.StatusOK, ClaimTaskReadResponse{State: TaskStateHeld, Held: ClaimTaskHeld(current.Held)})
		return
	}
	body := ClaimTaskReadResponse{State: TaskStateNone}
	if d := current.Delivery; d.ID != "" {
		body = ClaimTaskReadResponse{State: TaskStateTask, DeliveryID: d.ID, Task: current.Text, Started: current.Started(),
			More: current.More, Kind: ClaimTaskKind(d.Kind())}
	}
	if s.pool != nil && s.records != nil && c.Issue != "" {
		position, err := s.claimPosition(r.Context(), c)
		if err == nil && position.issue != nil {
			run, standing, runErr := s.claimRun(r.Context(), c, *position.issue)
			if err = runErr; err == nil && standing {
				body.Wait = WaitViewOf(*run)
			}
		}
		if err != nil {
			s.logRequestFailure(r, err, "api: a claim's wait could not be read for its current task", "claim", c.Token)
			s.writeFailure(w, r, http.StatusInternalServerError, "WAIT_READ_FAILED", "could not read the claim's wait")
			return
		}
	}
	s.writeAnswer(w, r, AnswerClaimTaskRead, http.StatusOK, body)
}

const taskNotCurrent = "This delivery is not the claim's current task, so nothing was recorded. Ask for the current task and work on that one."

func (s *server) startClaimTask(w http.ResponseWriter, r *http.Request, m *supervise.Machine, c supervise.Claim, delivery string) {
	deciding, decided := s.decision(r, c.Token)
	err := m.TaskStarted(deciding, c, delivery)
	decided()
	switch {
	case errors.Is(err, supervise.ErrTaskNotCurrent):
		s.writeFailure(w, r, http.StatusConflict, "TASK_NOT_CURRENT", taskNotCurrent)
	case err != nil:
		s.claimFailure(w, r, "the start of a task", c.Token, err)
	default:
		s.writeAnswer(w, r, AnswerClaimTask, http.StatusOK, ClaimTaskResponse{})
	}
}
