package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// releaseRefused answers 409 and reports true while the daemon's project release holds every
// start (Options.ProjectReleaseHolds), for a request that would start or prompt a role: an
// operator's spawn, retry, resume and deliver, either door's fresh session and compaction, and the
// controller's agent retry and resume and its pod update. Each such route asks it before it asks
// the claim anything, so the refused request changes nothing, except at the agent door, whose read
// of an operator's hold (agentDoor) answers SUSPENDED_BY_OPERATOR first. Each route that both refusals
// guard — the spawn, retry, resume, deliver, fresh session, compaction and pod update — asks this
// one before the project pause's (refusedWhilePaused, refusedForPause), so while a release holds
// and the project is paused too, a request gets PROJECT_RELEASED.
func (s *server) releaseRefused(w http.ResponseWriter, r *http.Request, request string) bool {
	if s.releaseHolds == nil || !s.releaseHolds() {
		return false
	}
	s.log.Info("api: refused a request that would start or prompt a role: the project release holds every start", "request", request)
	s.writeFailure(w, r, http.StatusConflict, projectReleased, request+" refused: "+ProjectReleaseHeldSentence)
	return true
}

// refusedWhilePaused refuses request for c's agent, answering PROJECT_PAUSED, while the project is
// paused and c is not the controller's claim (decision 20): a turn a paused project's role would
// start — a compaction, a fresh session, a resume or a retry the controller asks for, the
// operator's resume, retry, compaction, spawn or delivery — waits for the resume, and nothing of
// the claim changes. The pause flag decides (pause.Service.Paused), as it decides every launch the
// machines hold; the refusal names the standing pause when the store's read finds it. A stop, a
// suspension, an issue's status and the daemon's own status are not turns, and no caller of this
// asks of them. A claim of another project's issue, which the operator's spawn makes under the
// daemon's own project token, is refused as every other claim is, its spawn included: the daemon
// runs it.
func (s *server) refusedWhilePaused(w http.ResponseWriter, r *http.Request, request string, c supervise.Claim) bool {
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		return false
	}
	return s.refusedForPause(w, r, request, string(c.Token), "a paused project starts no turn of a role but the controller's", "claim", c.Token)
}

// refusedForPause answers request with 409 PROJECT_PAUSED while the project is paused, why
// saying what of the request the pause holds, and reports whether it answered. It is the one
// writer of that refusal: refusedWhilePaused's for a claim, and the controller's request for an
// issue's pod update round (issuePodUpdate), whose round would ask each role of the pod for a turn
// and replace the pod under them. The sentence says the project is paused and what lifts the
// refusal: the project's resume, named as the controller's `resume` operation of its `legion`
// tool and the operator's `legion project resume` (pauseLifts), so a caller that asked for an
// agent's resume or retry meaning the project's learns which operation that is. logArgs name what
// the request was about in the log line.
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

// pauseLifts is the sentence every PROJECT_PAUSED refusal ends with (refusedForPause): what lifts
// the pause, which is the project's resume and no action on one agent, named as each
// caller asks for it.
const pauseLifts = "The pause lifts only at the project's resume: the controller's resume operation of its legion tool, which names no issue, or the operator's legion project resume. Ask again once the project runs"
