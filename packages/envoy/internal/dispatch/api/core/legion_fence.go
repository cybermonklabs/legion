package core

import (
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// JudgedRaise counts and logs one raise of project's Legion fence by its outcome.
func (s *Server) JudgedRaise(project, outcome string, attrs ...any) {
	s.LegionFenceRaises.Inc([2]string{"outcome", outcome})
	slog.Info(legionFenceRaiseMessage, append([]any{"project", project, "outcome", outcome}, attrs...)...)
}

func writeFenceRefusal(w http.ResponseWriter, r *http.Request, instead apicode.Code) bool {
	if r == nil {
		return false
	}
	if instead == apicode.StaleEpoch {
		if answered, ok := r.Context().Value(staleEpochAnsweredKey{}).(*atomic.Bool); ok {
			answered.Store(true)
		}
		return false
	}
	refused := FenceRefusal(r.Context())
	if refused == nil {
		return false
	}
	w.Header().Del("Retry-After")
	w.Header().Del("WWW-Authenticate")
	WriteError(w, r, apicode.StaleEpoch, staleTransactionMessage(refused))
	return true
}

func refusesFenceRaiser(_ *Server, r *http.Request, actor model.Actor, _ bool) bool {
	daemon := LegionDaemonSessionPrefix + r.PathValue(CallerKindFactsOf(routing.CallerFenceRaiser).Path)
	return !CredentialProvesSession(actor) || !OwnDaemonCaller(actor, daemon)
}

func (s *Server) refuseFenceRaiser(w http.ResponseWriter, r *http.Request, rule routing.Caller) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	project := r.PathValue(CallerKindFactsOf(rule.Kind).Path)
	s.JudgedRaise(project, raiseOutcomeRefused, "caller", actor.ID, "code", CallerRuleRefusalCode(rule).Name())
	WriteError(w, r, CallerRuleRefusalCode(rule), "only the Legion daemon of "+project+" raises its fence: a credential that proves the session "+
		LegionDaemonSessionPrefix+project+", holds the "+model.ScopeLegionStatus+" scope and does not hold "+model.ScopePerson+
		"; the fence stays as it stood")
}

func (s *Server) refuseFenceInput(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if input := V2Body[PutLegionFenceInput](r); input.Epoch < 1 {
			s.JudgedRaise(r.PathValue("key"), raiseOutcomeInput, "code", apicode.FenceInput.Name())
			WriteError(w, r, apicode.FenceInput, "epoch must be a whole number from 1 to 9223372036854775807")
			return
		}
		handler(w, r)
	}
}
