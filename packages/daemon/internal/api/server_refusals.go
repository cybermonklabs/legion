package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// stopped answers 503 and reports true once the daemon's stop has begun (Options.Stopping): an
// operator's request that would change a claim is refused then, rather than decided without the
// claim's worker stream connection, which the stop closes for every claim no route holds. The
// caller asks only after it has recorded its claims (decision, RouteDecisions.begin), so a request
// recorded too late for the stop to keep its connections always finds the stop begun; closeTree's
// second record, after the root's close, is the one exception, and says why. A request reaches
// this once the stop has begun only if the server accepted it before the stop began, or while the
// halt waits on the supervisor's lock before the daemon's serve shuts the server down, which closes
// its listener.
func (s *server) stopped(w http.ResponseWriter, r *http.Request, request string) bool {
	refusal := s.stopRefusal(request)
	if refusal == "" {
		return false
	}
	s.refuse(w, r, http.StatusServiceUnavailable, refusal)
	return true
}

// stopRefusal is that refusal's sentence, and empty while the daemon runs: one caller writes it
// as its own answer (stopped), and one hands it back for a caller that answers something else
// around it (restartWorkedPhase, whose fresh session started the claim and reports only that
// nothing restarted its phase). The log line is written here, so a request refused by the stop
// is logged once whichever of the two gives it.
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

// projectReleased is the code of that refusal (Failure.Code): a controller's door reads its
// refusals by code, and an operator's command prints the sentence beside it.
const projectReleased = "PROJECT_RELEASED"

// releaseRefused writes the same project-release refusal the daemon's recovery effects return.
func (s *server) releaseRefused(w http.ResponseWriter, r *http.Request, request string) bool {
	refusal := s.releaseRefusal(request)
	if refusal == nil {
		return false
	}
	s.writeRecoveryRefusal(w, r, refusal)
	return true
}

// releaseRefusal reads the atomic project-release mark. It can run while a recovery holds the
// claim's machine lock without acquiring the project release's or the store's locks.
func (s *server) releaseRefusal(request string) *Refusal {
	if s.releaseHolds == nil || !s.releaseHolds() {
		return nil
	}
	s.log.Info("api: refused a request that would start or prompt a role: the project release holds every start", "request", request)
	return &Refusal{Status: http.StatusConflict, Code: projectReleased, Message: request + " refused: " + ProjectReleaseHeldSentence}
}

// refusedWhilePaused refuses work that would start a turn for a claim other than the controller.
// Both this path and the recovery effects use the same typed refusal.
func (s *server) refusedWhilePaused(w http.ResponseWriter, r *http.Request, request string, c supervise.Claim) bool {
	refusal := s.claimPauseRefusal(r.Context(), request, c)
	if refusal == nil {
		return false
	}
	s.writeRecoveryRefusal(w, r, refusal)
	return true
}

// refusedForPause answers the controller's pod-update request with the same pause body used
// for a claim. The request's sentence says which operation lifts the pause.
func (s *server) refusedForPause(w http.ResponseWriter, r *http.Request, request, of, why string, logArgs ...any) bool {
	body := s.pauseRefusal(r.Context(), request, of, why, logArgs...)
	if body == nil {
		return false
	}
	s.writeAnswer(w, r, AnswerRefusal, http.StatusConflict, *body)
	return true
}

func (s *server) pauseRefusal(ctx context.Context, request, of, why string, logArgs ...any) *PauseFailure {
	if s.pause == nil {
		return nil
	}
	id, paused := s.pause.Paused()
	if !paused {
		return nil
	}
	body := &PauseFailure{Failure: Failure{Code: projectPaused}}
	named := fmt.Sprintf("pause %d", id)
	standing, found, err := s.pause.OpenPause(ctx)
	switch {
	case err != nil:
		s.logContextFailure(ctx, err, "api: read the open pause for a refusal", "pause", id)
	case found:
		view := pauseViewOf(standing)
		body.Pause, named = &view, describePause(standing)
	}
	body.Error = fmt.Sprintf("%s of %s refused: the project is paused (%s), and %s; nothing of %s changed. %s",
		request, of, named, why, of, pauseLifts)
	s.log.Info("api: refused a request: the project is paused", append([]any{"request", request, "pause", id}, logArgs...)...)
	return body
}

// pauseLifts is the sentence every PROJECT_PAUSED refusal ends with (refusedForPause): what lifts
// the pause, which is the project's resume and no action on one agent, named as each
// caller asks for it.
const pauseLifts = "The pause lifts only at the project's resume: the controller's resume operation of its legion tool, which names no issue, or the operator's legion project resume. Ask again once the project runs"
