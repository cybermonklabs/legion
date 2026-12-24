package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow/enginewait"
)

func (s *server) waitForEngineEvents(w http.ResponseWriter, r *http.Request, held supervise.Claim, req WaitRequest, wakeAt time.Time) {
	stored, refusal, err := enginewait.DeclareEngineWait(r.Context(), s.pool, s.dispatchProject, string(held.Token), record.EngineWait{
		ID: req.WaitID, Issue: held.Issue, SessionID: held.Session, WaitingOn: req.WaitingOn,
		EndsOn: req.EndsOn, Deadline: wakeAt, DeclaredAt: s.now(),
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: a wait request failed", "route", r.URL.Path, "claim", held.Token, "code", "FACT_APPLY_FAILED")
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply the wait")
		return
	}
	if refusal != nil {
		if refusal.Code == "" {
			s.logWaitRefusal(r, held.Token, refusal.Status, "", refusal.Message)
			s.refuse(w, r, refusal.Status, refusal.Message)
		} else {
			s.refuseWait(w, r, held.Token, refusal.Status, refusal.Code, refusal.Message)
		}
		return
	}
	if s.engineWaitChanged != nil {
		s.engineWaitChanged()
	}
	s.writeAnswer(w, r, AnswerWait, http.StatusOK, WaitResponse{Wait: &WaitView{
		ID: stored.ID, Issue: stored.Issue, Claim: held.Token, WaitingOn: stored.WaitingOn,
		WakeAt: stored.Deadline, DeclaredAt: stored.DeclaredAt,
	}})
}
