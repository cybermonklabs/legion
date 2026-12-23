package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) stopped(w http.ResponseWriter, r *http.Request, request string) bool {
	refusal := s.stopRefusal(request)
	if refusal == "" {
		return false
	}
	s.refuse(w, r, http.StatusServiceUnavailable, refusal)
	return true
}

func (s *server) stopRefusal(request string) string {
	if s.stopping.Err() == nil {
		return ""
	}
	s.log.Info("api: refused an operator request: the daemon is stopping", "request", request)
	return request + " refused: the daemon is stopping; ask again once it is back"
}

// ProjectReleaseHeldSentence is the sentence every start the daemon's project release refuses is
// answered with: the routes' 409 (releaseRefused), and the daemon's launch check and outbox wait
// (internal/daemon's errProjectReleased), so an operator reads the same words wherever a start
// was held.
const ProjectReleaseHeldSentence = "the project release holds every start until the daemon's next boot"

const projectReleased = "PROJECT_RELEASED"

func (s *server) releaseRefused(w http.ResponseWriter, r *http.Request, request string) bool {
	if s.releaseHolds == nil || !s.releaseHolds() {
		return false
	}
	s.log.Info("api: refused a request that would start or prompt a role: the project release holds every start", "request", request)
	s.writeFailure(w, r, http.StatusConflict, projectReleased, request+" refused: "+ProjectReleaseHeldSentence)
	return true
}

func (s *server) refusedWhilePaused(w http.ResponseWriter, r *http.Request, request string, c supervise.Claim) bool {
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		return false
	}
	return s.refusedForPause(w, r, request, string(c.Token), "a paused project starts no turn of a role but the controller's", "claim", c.Token)
}

func (s *server) refusedForPause(w http.ResponseWriter, r *http.Request, request, of, why string, logArgs ...any) bool {
	if s.pause == nil {
		return false
	}
	id, paused := s.pause.Paused()
	if !paused {
		return false
	}
	body := PauseFailure{Failure: Failure{Code: projectPaused}}
	named := fmt.Sprintf("pause %d", id)
	standing, found, err := s.pause.OpenPause(r.Context())
	switch {
	case err != nil:
		s.logRequestFailure(r, err, "api: read the open pause for a refusal", "pause", id)
	case found:
		view := pauseViewOf(standing)
		body.Pause, named = &view, describePause(standing)
	}
	body.Error = fmt.Sprintf("%s of %s refused: the project is paused (%s), and %s; nothing of %s changed. %s",
		request, of, named, why, of, pauseLifts)
	s.log.Info("api: refused a request: the project is paused", append([]any{"request", request, "pause", id}, logArgs...)...)
	s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, body)
	return true
}

const pauseLifts = "The pause lifts only at the project's resume: the controller's resume operation of its legion tool, which names no issue, or the operator's legion project resume. Ask again once the project runs"
