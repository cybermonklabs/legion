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

// ProjectReleaseHeldSentence: a daemon left running does not wait for the next boot. The finish
// asks the task roster to read every issue again, and that read starts the task of each claim the
// release stopped whose task is owed, in this cluster, on the session it kept; the controller
// keeper starts the controller again too. That start clears the claim's mark, so no boot starts the
// claim a second time. A delivery to a claim the release stopped still waits for that claim's next
// start.
//
// A pause once the release has finished is taken, and the release's finish has already ended its
// hold of the project's starts: a finished release reads, asks, stops and deletes nothing more, and
// every claim it stopped is stored queued over the session it kept, with claims.release_stopped
// set, until the read of the task roster that the finish asks for starts it again where its task is
// owed; the pause stops each claim that read started, and the next boot comes up paused, holding
// the start of each claim still marked as a held start row until the resume (the controller gets no
// boot start and no pause hold, so the controller keeper starts the controller again once the
// release has finished, paused or not).
//
// Without role_service, a row of the daemon's own messages to a role that a project release holds
// waits unrun until the release finishes and spends no attempt, and nothing ends it while the
// release holds it. From then, a row for a role the release stopped waits for that role's next
// start, which the finish's read of the task roster or the daemon's next boot gives, until its
// session holds the role again; the hour cannot end it while that start is coming, and then runs
// from that session's ready.
const ProjectReleaseHeldSentence = "the project release holds every start until it finishes"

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
